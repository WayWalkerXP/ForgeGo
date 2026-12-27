// Package api implements forge's local HTTP/JSON API, Server-Sent Events (SSE)
// stream, and embedded HTMX Web UI served from a single Go binary.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/secrets"
	"github.com/waywalkerxp/forgego/internal/store"
	"github.com/waywalkerxp/forgego/web"
)

// ServerOptions configures an API Server.
type ServerOptions struct {
	Config   config.Config
	Store    *store.Store
	Pipeline *pipeline.Pipeline
	Runner   *jobs.Runner
	Bus      *jobs.EventBus
	Audible  *audible.Client
	Secrets  *secrets.Store
	Logger   *slog.Logger
	// Optional provider factories/overrides (primarily for tests).
	AIPrimary  ai.Provider
	AIFallback ai.Provider
}

// Server serves REST/JSON endpoints, `/api/events` SSE, and the embedded Gruvbox HTMX Web UI.
type Server struct {
	cfg        config.Config
	store      *store.Store
	pipeline   *pipeline.Pipeline
	runner     *jobs.Runner
	bus        *jobs.EventBus
	audible    *audible.Client
	secrets    *secrets.Store
	logger     *slog.Logger
	templates  *template.Template
	mux        *http.ServeMux
	handler    http.Handler
	aiPrimary  ai.Provider
	aiFallback ai.Provider

	aiMu sync.RWMutex

	m4bMu    sync.Mutex
	m4bCache map[string]cachedM4BCheck

	archMetaMu     sync.Mutex
	archMetaCache  map[string]cachedArchiveRowMeta
	archMetaLoaded map[pipeline.HoldingBucket]bool

	sseMu     sync.Mutex
	sseNextID uint64
	sseByIP   map[string][]*sseClientConn
}

type sseClientConn struct {
	id     uint64
	cancel context.CancelFunc
}

type cachedM4BCheck struct {
	size      int64
	mtimeNano int64
	result    media.M4BValidation
}

type cachedArchiveRowMeta struct {
	bucket   pipeline.HoldingBucket
	bytes    int64
	verified bool
}

// NewServer constructs a fully wired HTTP handler for forge serve.
func NewServer(opts ServerOptions) (*Server, error) {
	if opts.Store == nil {
		return nil, errors.New("api server requires a non-nil store")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	bus := opts.Bus
	if bus == nil {
		if opts.Runner != nil {
			bus = opts.Runner.Bus()
		} else {
			bus = jobs.NewEventBus()
		}
	}
	runner := opts.Runner
	if runner == nil {
		runner = jobs.NewRunner(opts.Config.Concurrency, opts.Store, bus, logger)
	}
	pipe := opts.Pipeline
	if pipe == nil {
		pipe = pipeline.New(opts.Config, opts.Store, logger)
	}
	sec := opts.Secrets
	if sec == nil {
		sec = secrets.Open(opts.Config.Paths.StateDir)
	}
	aud := opts.Audible
	if aud == nil && opts.Config.Audible.Enabled {
		aud = audible.NewClient(audible.ClientOptions{
			Store:          opts.Store,
			DefaultRegion:  opts.Config.Audible.Region,
			CacheTTL:       opts.Config.Audible.CacheTTL,
			RequestTimeout: opts.Config.Audible.RequestTimeout,
		})
	}
	pipe.SetAudible(aud)

	tmpl, err := template.ParseFS(web.Assets, "templates/*.html", "templates/partials/*.html")
	if err != nil {
		return nil, fmt.Errorf("parsing embedded templates: %w", err)
	}

	s := &Server{
		cfg:        opts.Config,
		store:      opts.Store,
		pipeline:   pipe,
		runner:     runner,
		bus:        bus,
		audible:    aud,
		secrets:    sec,
		logger:     logger,
		templates:  tmpl,
		mux:        http.NewServeMux(),
		aiPrimary:  opts.AIPrimary,
		aiFallback:    opts.AIFallback,
		m4bCache:       make(map[string]cachedM4BCheck),
		archMetaCache:  make(map[string]cachedArchiveRowMeta),
		archMetaLoaded: make(map[pipeline.HoldingBucket]bool),
		sseByIP:        make(map[string][]*sseClientConn),
	}

	if err := s.registerRoutes(); err != nil {
		return nil, err
	}
	s.handler = s.withMiddleware(s.mux)
	return s, nil
}

// Handler returns the root http.Handler with middleware attached.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() error {
	staticSub, err := fs.Sub(web.Assets, "static")
	if err != nil {
		return fmt.Errorf("mounting embedded static assets: %w", err)
	}
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticSub))))
	s.mux.HandleFunc("GET /favicon.ico", s.handleFavicon)

	// JSON REST API
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/books", s.handleListBooksAPI)
	s.mux.HandleFunc("GET /api/books/{id}", s.handleGetBookAPI)
	s.mux.HandleFunc("GET /api/books/{id}/cover", s.handleBookCover)
	s.mux.HandleFunc("GET /api/audio/{id}", s.handleAudioStream)
	s.mux.HandleFunc("PUT /api/books/{id}/metadata", s.handleUpdateBookMetadataAPI)
	s.mux.HandleFunc("POST /api/books/{id}/ready", s.handleToggleBookReadyAPI)
	s.mux.HandleFunc("POST /api/books/{id}/audible/search", s.handleAudibleSearchBookAPI)
	s.mux.HandleFunc("POST /api/books/{id}/duplicate/resolve", s.handleResolveDuplicateAPI)
	s.mux.HandleFunc("POST /api/books/{id}/clean", s.handleCleanBookAPI)
	s.mux.HandleFunc("DELETE /api/books/{id}", s.handleDeleteBookAPI)
	s.mux.HandleFunc("GET /api/proposals", s.handleListProposalsAPI)
	s.mux.HandleFunc("GET /api/proposals/{id}", s.handleGetProposalAPI)
	s.mux.HandleFunc("POST /api/proposals/{id}/approve", s.handleApproveProposalAPI)
	s.mux.HandleFunc("POST /api/proposals/{id}/reject", s.handleRejectProposalAPI)
	s.mux.HandleFunc("POST /api/proposals/{id}/acknowledge", s.handleAcknowledgeProposalAPI)
	s.mux.HandleFunc("POST /api/proposals/acknowledge-resolved", s.handleAcknowledgeResolvedProposalsAPI)
	s.mux.HandleFunc("GET /api/jobs", s.handleListJobsAPI)
	s.mux.HandleFunc("POST /api/jobs/{id}/cancel", s.handleCancelJobAPI)
	s.mux.HandleFunc("POST /api/pipeline/scan", s.handlePipelineScanAPI)
	s.mux.HandleFunc("POST /api/pipeline/run", s.handlePipelineRunAPI)
	s.mux.HandleFunc("POST /api/incoming/upload", s.handleIncomingUploadAPI)
	s.mux.HandleFunc("GET /api/incoming/{id}/tracks", s.handleGetIncomingTracksAPI)
	s.mux.HandleFunc("POST /api/incoming/{id}/tracks", s.handleSaveIncomingTracksAPI)
	s.mux.HandleFunc("POST /api/library/sync", s.handleLibrarySyncAPI)
	s.mux.HandleFunc("GET /api/library/health", s.handleLibraryHealthAPI)
	s.mux.HandleFunc("GET /api/library/entities", s.handleListLibraryEntitiesAPI)
	s.mux.HandleFunc("POST /api/library/normalize/preview", s.handlePreviewBatchNormalizeAPI)
	s.mux.HandleFunc("POST /api/library/normalize", s.handleEnqueueBatchNormalizeAPI)
	s.mux.HandleFunc("GET /api/library/series", s.handleListLibrarySeriesAPI)
	s.mux.HandleFunc("POST /api/library/series/sync", s.handleSyncLibrarySeriesAPI)
	s.mux.HandleFunc("GET /api/library/series/{key}", s.handleGetLibrarySeriesAPI)
	s.mux.HandleFunc("POST /api/library/series/{key}/watch", s.handleToggleSeriesWatchAPI)
	s.mux.HandleFunc("POST /api/library/series/{key}/check", s.handleCheckSingleSeriesAPI)
	s.mux.HandleFunc("POST /api/library/series/{key}/audible-id", s.handleSetSeriesAudibleIDAPI)
	s.mux.HandleFunc("POST /api/library/series/{key}/ignore", s.handleIgnoreSeriesEntryAPI)
	s.mux.HandleFunc("POST /api/library/series/{key}/unignore", s.handleUnignoreSeriesEntryAPI)
	s.mux.HandleFunc("DELETE /api/library/series/{key}/ignore", s.handleUnignoreSeriesEntryAPI)
	s.mux.HandleFunc("GET /api/library/duplicates", s.handleListLibraryDuplicatesAPI)
	s.mux.HandleFunc("POST /api/library/duplicates/scan", s.handleEnqueueLibraryDuplicateScanAPI)
	s.mux.HandleFunc("POST /api/library/duplicates/groups/{id}/move-holding", s.handleMoveDuplicateLoserAPI)
	s.mux.HandleFunc("POST /api/library/duplicates/groups/{id}/delete", s.handleDeleteDuplicateLoserAPI)
	s.mux.HandleFunc("POST /api/library/duplicates/groups/{id}/transplant", s.handleTransplantDuplicateAPI)
	s.mux.HandleFunc("POST /api/library/duplicates/groups/{id}/recommend", s.handleRecommendDuplicateAPI)
	s.mux.HandleFunc("POST /api/library/duplicates/groups/{id}/ignore", s.handleIgnoreDuplicateAPI)
	s.mux.HandleFunc("POST /api/library/duplicates/ignored/unignore", s.handleUnignoreDuplicateAPI)
	s.mux.HandleFunc("DELETE /api/library/duplicates/ignored", s.handleUnignoreDuplicateAPI)
	s.mux.HandleFunc("GET /api/duplicates/ignored/export", s.handleExportIgnoredDuplicatesAPI)
	s.mux.HandleFunc("GET /api/library/duplicates/ignored/export", s.handleExportIgnoredDuplicatesAPI)
	s.mux.HandleFunc("GET /api/operations", s.handleListOperationsAPI)
	s.mux.HandleFunc("POST /api/operations/{id}/revert", s.handleRevertOperationAPI)
	s.mux.HandleFunc("GET /api/archive", s.handleListArchiveAPI)
	s.mux.HandleFunc("GET /api/archive/{id}/cover", s.handleArchiveCover)
	s.mux.HandleFunc("GET /api/archive/{id}/audio", s.handleHoldingAudioStream)
	s.mux.HandleFunc("POST /api/archive/{id}/reviewed", s.handleToggleArchiveReviewedAPI)
	s.mux.HandleFunc("POST /api/archive/delete-reviewed", s.handleDeleteReviewedArchiveAPI)
	s.mux.HandleFunc("DELETE /api/archive/{id}", s.handleDeleteArchiveEntryAPI)
	s.mux.HandleFunc("GET /api/settings", s.handleGetSettingsAPI)
	s.mux.HandleFunc("PUT /api/settings", s.handleSaveSettingsAPI)
	s.mux.HandleFunc("POST /api/settings/models", s.handleListModelsAPI)
	s.mux.HandleFunc("GET /api/prompts", s.handleGetPromptsAPI)
	s.mux.HandleFunc("POST /api/prompts", s.handleSavePromptAPI)
	s.mux.HandleFunc("GET /api/events", s.handleSSE)

	// Embedded HTMX Web UI pages (Incoming first, then Library)
	s.mux.HandleFunc("GET /{$}", s.handleIncomingPage)
	s.mux.HandleFunc("GET /library", s.handleLibraryPage)
	s.mux.HandleFunc("GET /review", s.handleReviewPage)
	s.mux.HandleFunc("GET /jobs", s.handleJobsPage)
	s.mux.HandleFunc("GET /holding", s.handleArchivePage)
	s.mux.HandleFunc("GET /archive", s.handleArchivePage)
	s.mux.HandleFunc("GET /settings", s.handleSettingsPage)

	// HTMX fragment routes
	s.mux.HandleFunc("GET /ui/nav/counts", s.handleNavCountsUI)
	s.mux.HandleFunc("GET /ui/incoming/table", s.handleIncomingTableUI)
	s.mux.HandleFunc("GET /ui/incoming/{id}/tracks", s.handleIncomingTracksModalUI)
	s.mux.HandleFunc("GET /ui/library/lens", s.handleLibraryLensUI)
	s.mux.HandleFunc("GET /ui/library/health/table", s.handleLibraryHealthTableUI)
	s.mux.HandleFunc("GET /ui/library/health/entities", s.handleLibraryEntitiesListUI)
	s.mux.HandleFunc("POST /ui/library/health/normalize/preview", s.handleNormalizePreviewUI)
	s.mux.HandleFunc("POST /ui/library/health/normalize", s.handleEnqueueNormalizeUI)
	s.mux.HandleFunc("GET /ui/library/series/list", s.handleLibrarySeriesListUI)
	s.mux.HandleFunc("POST /ui/library/series/sync", s.handleSyncLibrarySeriesUI)
	s.mux.HandleFunc("GET /ui/library/series/{key}/books", s.handleLibrarySeriesBooksUI)
	s.mux.HandleFunc("POST /ui/library/series/{key}/watch", s.handleToggleSeriesWatchUI)
	s.mux.HandleFunc("POST /ui/library/series/{key}/check", s.handleCheckSingleSeriesUI)
	s.mux.HandleFunc("POST /ui/library/series/{key}/audible-id", s.handleSetSeriesAudibleIDUI)
	s.mux.HandleFunc("POST /ui/library/series/{key}/ignore", s.handleIgnoreSeriesEntryUI)
	s.mux.HandleFunc("POST /ui/library/series/{key}/unignore", s.handleUnignoreSeriesEntryUI)
	s.mux.HandleFunc("GET /ui/library/duplicates/list", s.handleLibraryDuplicatesListUI)
	s.mux.HandleFunc("POST /ui/library/duplicates/scan", s.handleLibraryDuplicatesScanUI)
	s.mux.HandleFunc("POST /ui/library/duplicates/groups/{id}/move-holding", s.handleMoveDuplicateLoserUI)
	s.mux.HandleFunc("GET /ui/library/duplicates/groups/{id}/transplant", s.handleTransplantDuplicateModalUI)
	s.mux.HandleFunc("POST /ui/library/duplicates/groups/{id}/transplant", s.handleTransplantDuplicateUI)
	s.mux.HandleFunc("POST /ui/library/duplicates/groups/{id}/recommend", s.handleRecommendDuplicateUI)
	s.mux.HandleFunc("GET /ui/library/duplicates/groups/{id}/ignore-modal", s.handleIgnoreDuplicateModalUI)
	s.mux.HandleFunc("POST /ui/library/duplicates/groups/{id}/ignore", s.handleIgnoreDuplicateUI)
	s.mux.HandleFunc("POST /ui/library/duplicates/ignored/unignore", s.handleUnignoreDuplicateUI)
	s.mux.HandleFunc("GET /ui/books/table", s.handleBooksTableUI)
	s.mux.HandleFunc("GET /ui/player/{id}", s.handlePlayerUI)
	s.mux.HandleFunc("GET /ui/books/{id}/modal", s.handleBookModalUI)
	s.mux.HandleFunc("POST /ui/books/{id}/metadata", s.handleSaveBookMetadataUI)
	s.mux.HandleFunc("POST /ui/books/{id}/ready", s.handleToggleBookReadyUI)
	s.mux.HandleFunc("POST /ui/books/{id}/audible/search", s.handleAudibleSearchUI)
	s.mux.HandleFunc("POST /ui/books/{id}/audible/compare", s.handleAudibleCompareUI)
	s.mux.HandleFunc("GET /ui/books/{id}/duplicate", s.handleDuplicateModalUI)
	s.mux.HandleFunc("POST /ui/books/{id}/duplicate/resolve", s.handleResolveDuplicateUI)
	s.mux.HandleFunc("POST /ui/books/{id}/clean", s.handleCleanBookUI)
	s.mux.HandleFunc("POST /ui/books/{id}/delete", s.handleDeleteBookUI)
	s.mux.HandleFunc("GET /ui/books/{id}/delete-confirm", s.handleBookDeleteConfirmUI)
	s.mux.HandleFunc("POST /ui/books/{id}/delete-file", s.handleDeleteBookFileUI)
	s.mux.HandleFunc("GET /ui/proposals/list", s.handleProposalListUI)
	s.mux.HandleFunc("GET /ui/proposals/{id}", s.handleProposalDetailUI)
	s.mux.HandleFunc("POST /ui/proposals/{id}/approve", s.handleApproveProposalUI)
	s.mux.HandleFunc("POST /ui/proposals/{id}/reject", s.handleRejectProposalUI)
	s.mux.HandleFunc("POST /ui/proposals/{id}/revert", s.handleRevertProposalUI)
	s.mux.HandleFunc("POST /ui/proposals/{id}/acknowledge", s.handleAcknowledgeProposalUI)
	s.mux.HandleFunc("POST /ui/proposals/acknowledge-resolved", s.handleAcknowledgeResolvedProposalsUI)
	s.mux.HandleFunc("GET /ui/jobs/table", s.handleJobsTableUI)
	s.mux.HandleFunc("POST /ui/jobs/{id}/cancel", s.handleCancelJobUI)
	s.mux.HandleFunc("GET /ui/operations/table", s.handleOperationsTableUI)
	s.mux.HandleFunc("POST /ui/operations/{id}/revert", s.handleRevertOperationUI)
	s.mux.HandleFunc("GET /ui/holding/lens", s.handleHoldingLensUI)
	s.mux.HandleFunc("GET /ui/archive/lens", s.handleHoldingLensUI)
	s.mux.HandleFunc("GET /ui/archive/table", s.handleArchiveTableUI)
	s.mux.HandleFunc("GET /ui/archive/{id}/player", s.handleHoldingPlayerUI)
	s.mux.HandleFunc("GET /ui/archive/{id}/compare", s.handleArchiveCompareModalUI)
	s.mux.HandleFunc("POST /ui/archive/{id}/reviewed", s.handleToggleArchiveReviewedUI)
	s.mux.HandleFunc("POST /ui/archive/{id}/delete", s.handleDeleteArchiveEntryUI)
	s.mux.HandleFunc("POST /ui/archive/delete-reviewed", s.handleDeleteReviewedArchiveUI)
	s.mux.HandleFunc("POST /ui/settings/save", s.handleSaveSettingsUI)
	s.mux.HandleFunc("POST /ui/settings/clear-key", s.handleClearKeyUI)
	s.mux.HandleFunc("POST /ui/settings/models", s.handleFetchModelsUI)
	s.mux.HandleFunc("POST /ui/settings/prompt", s.handleSavePromptUI)
	s.mux.HandleFunc("POST /ui/actions/scan", s.handleScanActionUI)
	s.mux.HandleFunc("POST /ui/actions/run", s.handleRunActionUI)
	s.mux.HandleFunc("POST /ui/actions/library-sync", s.handleLibrarySyncActionUI)

	return nil
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap exposes the underlying http.ResponseWriter so http.NewResponseController
// can adjust per-request read/write deadlines (e.g. for multi-GB uploads).
func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")

		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)

		if !strings.HasPrefix(r.URL.Path, "/static/") && r.URL.Path != "/favicon.ico" && r.URL.Path != "/api/events" {
			s.logger.Info("http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", sw.status,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		}
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAPIError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(web.Assets, "static/favicon.ico")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/x-icon")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func parseIntQuery(r *http.Request, key string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 0 {
		return def
	}
	return v
}

func parsePathID(r *http.Request, param string) (int64, error) {
	raw := strings.TrimSpace(r.PathValue(param))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid %s %q", param, raw)
	}
	return id, nil
}

// resolveBookFilePath maps a book's RelativePath in SQLite to an existing path on disk.
func (s *Server) resolveBookFilePath(book store.Book) (string, error) {
	if book.RelativePath == "" {
		return "", errors.New("book has empty relative_path")
	}
	if filepath.IsAbs(book.RelativePath) {
		if _, err := os.Stat(book.RelativePath); err == nil {
			return book.RelativePath, nil
		}
		return "", fmt.Errorf("book file not found at %q", book.RelativePath)
	}
	for _, root := range []string{s.cfg.Paths.LibraryDir, s.cfg.Paths.OutputDir, s.cfg.Paths.IncomingDir} {
		if root == "" {
			continue
		}
		cand := filepath.Join(root, filepath.FromSlash(book.RelativePath))
		if _, err := os.Stat(cand); err == nil {
			return cand, nil
		}
	}
	return "", fmt.Errorf("book file %q not found under configured directories", book.RelativePath)
}

func (s *Server) buildAIService(ctx context.Context) *ai.Service {
	s.aiMu.RLock()
	injectedPrimary := s.aiPrimary
	injectedFallback := s.aiFallback
	s.aiMu.RUnlock()

	effectiveCfg := s.effectiveConfig(ctx)
	return ai.NewService(ai.ServiceOptions{
		Config:   effectiveCfg,
		Store:    s.store,
		Pipeline: s.pipeline,
		Audible:  s.audible,
		Bus:      s.bus,
		Primary:  injectedPrimary,
		Fallback: injectedFallback,
		Logger:   s.logger,
	})
}

func (s *Server) effectiveConfig(ctx context.Context) config.Config {
	cfg := s.cfg
	if saved, err := s.store.GetAISettings(ctx); err == nil {
		cfg.AI.Enabled = saved.Enabled
		if saved.ActiveProvider != "" {
			cfg.AI.ActiveProvider = saved.ActiveProvider
		}
		cfg.AI.FallbackProvider = saved.FallbackProvider
		cfg.AI.AutoApplyThreshold = saved.AutoApplyThreshold
		if saved.LocalBaseURL != "" {
			cfg.AI.Local.BaseURL = saved.LocalBaseURL
		}
		if saved.LocalModel != "" {
			cfg.AI.Local.Model = saved.LocalModel
		}
		if saved.GeminiBaseURL != "" {
			cfg.AI.Gemini.BaseURL = saved.GeminiBaseURL
		}
		if saved.GeminiModel != "" {
			cfg.AI.Gemini.Model = saved.GeminiModel
		}
	}

	// Stored secrets take precedence over empty config values.
	if val, err := s.secrets.Get(secrets.KeyLocalAI); err == nil && val != "" {
		cfg.AI.Local.APIKey = config.Secret(val)
	}
	if val, err := s.secrets.Get(secrets.KeyGeminiAI); err == nil && val != "" {
		cfg.AI.Gemini.APIKey = config.Secret(val)
	}
	return cfg
}
