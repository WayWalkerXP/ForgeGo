package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

// BookMetadataUpdateRequest updates editable metadata fields on a book.
type BookMetadataUpdateRequest struct {
	Author          string   `json:"author"`
	Title           string   `json:"title"`
	Subtitle        string   `json:"subtitle"`
	Series          string   `json:"series"`
	SeriesIndex     string   `json:"series_index"`
	Narrator        string   `json:"narrator"`
	Year            *int     `json:"year"`
	Genre           string   `json:"genre"`
	Publisher       string   `json:"publisher"`
	Language        string   `json:"language"`
	AudibleASIN     string   `json:"audible_asin"`
	Comment         string   `json:"comment"`
	CoverURL        string   `json:"cover_url"`
	UseAudibleCover bool     `json:"use_audible_cover"`
	IncludeInRun    *bool    `json:"include_in_run,omitempty"`
	MatchConfidence *float64 `json:"match_confidence,omitempty"`
	RuntimeWarning  string   `json:"runtime_warning,omitempty"`
	PreserveBitrate *bool    `json:"preserve_bitrate,omitempty"`
	ShelfSuffix     *string  `json:"shelf_suffix,omitempty"`
}

// DuplicateResolveRequest describes how to resolve an incoming book flagged as a duplicate.
type DuplicateResolveRequest struct {
	Action          string `json:"action"`
	CopyLibraryTags bool   `json:"copy_library_tags"`
	PreserveBitrate *bool  `json:"preserve_bitrate,omitempty"`
	ShelfSuffix     string `json:"shelf_suffix"`
}

// AudibleSearchRequest queries Audible for matches against a specific book.
type AudibleSearchRequest struct {
	Title  string `json:"title"`
	Author string `json:"author"`
	ASIN   string `json:"asin"`
	Region string `json:"region"`
}

// AudibleSearchResponse returns ranked Audible candidates ordered highest -> lowest confidence.
type AudibleSearchResponse struct {
	QueryMode  string                    `json:"query_mode"` // "asin" or "search"
	Region     string                    `json:"region"`
	Candidates []audible.RankedCandidate `json:"candidates"`
}

func (s *Server) handleLibrarySyncAPI(w http.ResponseWriter, r *http.Request) {
	job, err := s.enqueueLibrarySync(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

func (s *Server) enqueueLibrarySync(ctx context.Context) (store.Job, error) {
	if !s.cfg.CanShelve() {
		return store.Job{}, errors.New("paths.library_dir is not configured")
	}
	job, _, err := s.runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeLibrarySync,
		Fn: func(runCtx context.Context, report jobs.ProgressReporter) error {
			report(2)
			if _, err := s.pipeline.SyncLibrary(runCtx, func(pct float64) {
				report(pct)
			}); err != nil {
				return err
			}
			report(100)
			s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
			return nil
		},
	})
	return job, err
}

func (s *Server) handleBookCover(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	book, err := s.store.GetBook(r.Context(), forgeID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var (
		data []byte
		mime string
	)
	if audioPath, err := s.resolveBookAudioFile(book); err == nil {
		data, mime, _ = media.ExtractCoverOrFolder(r.Context(), audioPath)
	}
	if len(data) == 0 {
		if artifacts, err := s.store.ListArtifactsByBook(r.Context(), forgeID); err == nil {
			for i := len(artifacts) - 1; i >= 0; i-- {
				if artifacts[i].ArtifactType != store.ArtifactCover {
					continue
				}
				if raw, rdErr := os.ReadFile(artifacts[i].Path); rdErr == nil && len(raw) > 0 {
					data = raw
					mime = http.DetectContentType(raw)
					break
				}
			}
		}
	}
	if len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleAudioStream(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	book, err := s.store.GetBook(r.Context(), forgeID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "failed to look up book", http.StatusInternalServerError)
		return
	}

	var audioPath string
	trackRel := strings.TrimSpace(r.URL.Query().Get("track"))
	if trackRel == "" {
		trackRel = strings.TrimSpace(r.URL.Query().Get("rel_path"))
	}
	if trackRel != "" {
		bookPath, resolveErr := s.resolveBookFilePath(book)
		if resolveErr != nil {
			http.NotFound(w, r)
			return
		}
		validated, _, trackErr := pipeline.ResolveBookTrackFile(bookPath, trackRel)
		if trackErr != nil {
			if errors.Is(trackErr, pipeline.ErrInvalidTrackPath) {
				http.Error(w, "invalid track path", http.StatusBadRequest)
				return
			}
			http.NotFound(w, r)
			return
		}
		audioPath = validated
	} else {
		audioPath, err = s.resolveBookAudioFile(book)
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}

	switch strings.ToLower(filepath.Ext(audioPath)) {
	case ".m4b", ".m4a":
		w.Header().Set("Content-Type", "audio/mp4")
	case ".aac":
		w.Header().Set("Content-Type", "audio/aac")
	}
	http.ServeFile(w, r, audioPath)
}

func (s *Server) handleUpdateBookMetadataAPI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	var req BookMetadataUpdateRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid metadata JSON")
		return
	}
	updated, op, err := s.saveBookMetadata(r.Context(), forgeID, req)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "book not found")
			return
		}
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	resp := map[string]any{"book": updated}
	if op != nil {
		resp["operation"] = op
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleToggleBookReadyAPI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	var payload struct {
		IncludeInRun *bool `json:"include_in_run"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}
	updated, err := s.toggleBookReady(r.Context(), forgeID, payload.IncludeInRun)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "book not found")
			return
		}
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"book": updated})
}

func (s *Server) handleAudibleSearchBookAPI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	var req AudibleSearchRequest
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid audible search JSON")
			return
		}
	}
	res, err := s.searchAudibleForBook(r.Context(), forgeID, req)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, err.Error())
			return
		}
		writeAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) cancelActiveBookJobs(ctx context.Context, forgeID string) {
	if s.runner == nil {
		return
	}
	list, err := s.store.ListJobs(ctx, store.JobFilter{ForgeID: forgeID, Limit: 50})
	if err != nil {
		return
	}
	for _, j := range list {
		if j.Status == store.JobStatusQueued || j.Status == store.JobStatusRunning {
			s.runner.Cancel(j.ID)
		}
	}
}

func (s *Server) handleDeleteBookAPI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	if r.URL.Query().Get("delete_file") == "true" {
		s.cancelActiveBookJobs(r.Context(), forgeID)
		res, err := s.pipeline.DeleteBookPermanently(r.Context(), forgeID)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrNotFound):
				writeAPIError(w, http.StatusNotFound, "book not found")
			case errors.Is(err, pipeline.ErrPathOutsideRoots):
				writeAPIError(w, http.StatusBadRequest, err.Error())
			default:
				writeAPIError(w, http.StatusInternalServerError, err.Error())
			}
			return
		}
		s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: forgeID})
		writeJSON(w, http.StatusOK, map[string]any{
			"deleted":      forgeID,
			"deleted_path": res.DeletedPath,
			"was_missing":  res.WasMissing,
		})
		return
	}

	_ = s.store.ClearDuplicateLinks(r.Context(), forgeID)
	if err := s.store.DeleteBook(r.Context(), forgeID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "book not found")
			return
		}
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: forgeID})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": forgeID})
}

func (s *Server) handleResolveDuplicateAPI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	var payload DuplicateResolveRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&payload); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid duplicate resolution JSON")
		return
	}
	msg, err := s.resolveDuplicate(r.Context(), forgeID, payload)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, err.Error())
			return
		}
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": msg})
}

func (s *Server) resolveDuplicate(ctx context.Context, incomingForgeID string, req DuplicateResolveRequest) (string, error) {
	inc, err := s.store.GetBook(ctx, incomingForgeID)
	if err != nil {
		return "", err
	}
	name := bookDisplayName(inc)

	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "discard_incoming":
		movedTo, err := s.pipeline.DiscardIncomingDuplicate(ctx, incomingForgeID)
		if err != nil {
			return "", err
		}
		s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: incomingForgeID})
		if movedTo != "" {
			return fmt.Sprintf("Moved duplicate incoming %q to duplicates (%s)", name, filepath.Base(movedTo)), nil
		}
		return fmt.Sprintf("Removed duplicate incoming %q", name), nil

	case "replace_library":
		updated, archivedPath, err := s.pipeline.ReplaceLibraryWithIncoming(ctx, incomingForgeID, pipeline.ReplaceDuplicateOptions{
			CopyLibraryTags: req.CopyLibraryTags,
			PreserveBitrate: req.PreserveBitrate,
		})
		if err != nil {
			return "", err
		}
		s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: updated.ForgeID})
		var notes []string
		if req.CopyLibraryTags {
			notes = append(notes, "copied curated library tags")
		}
		if updated.PreserveBitrate {
			notes = append(notes, "keeping source bitrate")
		}
		suffix := ""
		if len(notes) > 0 {
			suffix = " (" + strings.Join(notes, ", ") + ")"
		}
		display := bookDisplayName(updated)
		if archivedPath != "" {
			return fmt.Sprintf("Archived old library copy of %q and queued replacement%s", display, suffix), nil
		}
		return fmt.Sprintf("Removed old library record for %q - incoming copy ready%s", display, suffix), nil

	case "keep_both":
		updated, targetDir, err := s.pipeline.KeepBothIncomingDuplicate(ctx, incomingForgeID, req.ShelfSuffix)
		if err != nil {
			return "", err
		}
		s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: updated.ForgeID})
		if targetDir != "" {
			return fmt.Sprintf("Keeping both copies of %q (separate library folder: %s)", name, targetDir), nil
		}
		return fmt.Sprintf("Cleared duplicate flag on %q (keeping both copies)", name), nil

	default:
		return "", fmt.Errorf("unknown duplicate action %q", req.Action)
	}
}

// --- Shared book edit, readiness, and manual Audible lookup logic ---

func (s *Server) toggleBookReady(ctx context.Context, forgeID string, explicit *bool) (store.Book, error) {
	book, err := s.store.GetBook(ctx, forgeID)
	if err != nil {
		return store.Book{}, err
	}
	if book.Disposition == store.DispositionShelved || book.Disposition == store.DispositionMissing {
		return store.Book{}, errors.New("only incoming books can be queued for pipeline runs")
	}

	next := !book.IncludeInRun
	if explicit != nil {
		next = *explicit
	}
	if next {
		if !pipeline.HasValidCoreMetadata(book.Author, book.Title) {
			return store.Book{}, fmt.Errorf("%w: fill in both Author and Title before marking ready", pipeline.ErrMissingCoreMetadata)
		}
		if strings.TrimSpace(book.DuplicateOf) != "" {
			return store.Book{}, errors.New("cannot mark ready while flagged as a duplicate: click Duplicate to compare, replace, or disambiguate")
		}
		if dupID, _, collided := s.pipeline.DetectIncomingCollision(ctx, book); collided {
			book.DuplicateOf = dupID
			book.IncludeInRun = false
			_, _ = s.store.UpdateBook(ctx, book)
			s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: forgeID})
			return store.Book{}, errors.New("matches an existing Library book: click Duplicate to compare, replace, or disambiguate")
		}
	}

	updated, err := s.store.SetBookIncludeInRun(ctx, forgeID, next)
	if err != nil {
		return store.Book{}, err
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: forgeID})
	return updated, nil
}

func (s *Server) saveBookMetadata(ctx context.Context, forgeID string, req BookMetadataUpdateRequest) (store.Book, *store.Operation, error) {
	book, err := s.store.GetBook(ctx, forgeID)
	if err != nil {
		return store.Book{}, nil, err
	}

	author := strings.TrimSpace(req.Author)
	title := strings.TrimSpace(req.Title)
	subtitle := strings.TrimSpace(req.Subtitle)
	series := strings.TrimSpace(req.Series)
	seriesIndex := strings.TrimSpace(req.SeriesIndex)
	narrator := strings.TrimSpace(req.Narrator)
	genre := strings.TrimSpace(req.Genre)
	publisher := strings.TrimSpace(req.Publisher)
	language := strings.TrimSpace(req.Language)
	asin := strings.ToUpper(strings.TrimSpace(req.AudibleASIN))
	comment := strings.TrimSpace(req.Comment)
	coverURL := strings.TrimSpace(req.CoverURL)

	var yearPtr *int
	if req.Year != nil && *req.Year > 0 {
		if *req.Year < 1800 || *req.Year > 2100 {
			return store.Book{}, nil, fmt.Errorf("year %d must be between 1800 and 2100", *req.Year)
		}
		y := *req.Year
		yearPtr = &y
	}

	// Hard gate: cannot mark ready without valid Author and Title.
	if req.IncludeInRun != nil && *req.IncludeInRun {
		if !pipeline.HasValidCoreMetadata(author, title) {
			return store.Book{}, nil, fmt.Errorf("%w: both Author and Title are required to mark ready", pipeline.ErrMissingCoreMetadata)
		}
	}

	// Library (shelved) books write tags immediately to both SQLite and the audio file on disk.
	if book.Disposition == store.DispositionShelved {
		if !pipeline.HasValidCoreMetadata(author, title) {
			return store.Book{}, nil, fmt.Errorf("%w: both Author and Title are required", pipeline.ErrMissingCoreMetadata)
		}
		filePath, err := s.resolveBookAudioFile(book)
		if err != nil {
			return store.Book{}, nil, err
		}

		strPtr := func(v string) *string { return &v }
		yearVal := 0
		if yearPtr != nil {
			yearVal = *yearPtr
		}
		idCopy := book.ForgeID
		patch := media.TagPatch{
			ForgeID:     &idCopy,
			Author:      strPtr(author),
			AlbumArtist: strPtr(author),
			Title:       strPtr(title),
			Album:       strPtr(title),
			Subtitle:    strPtr(subtitle),
			Series:      strPtr(series),
			SeriesIndex: strPtr(seriesIndex),
			Narrator:    strPtr(narrator),
			Year:        &yearVal,
			Genre:       strPtr(genre),
			Publisher:   strPtr(publisher),
			Language:    strPtr(language),
			AudibleASIN: strPtr(asin),
			Comment:     strPtr(comment),
		}

		op, _, err := s.pipeline.ApplyTagPatch(
			ctx,
			book.ForgeID,
			filePath,
			patch,
			store.SourceManual,
			store.OperationTagWrite,
			"",
			nil,
		)
		if err != nil {
			return store.Book{}, nil, err
		}

		// Optionally download & embed Audible cover art onto the library M4B.
		if req.UseAudibleCover && coverURL != "" {
			imgData, _, dlErr := media.DownloadCover(ctx, coverURL, nil)
			if dlErr != nil {
				return store.Book{}, &op, fmt.Errorf("tags saved, but downloading Audible cover failed: %w", dlErr)
			}
			if embErr := media.EmbedCover(ctx, filePath, imgData, s.cfg.Safety.SafeTagWrites); embErr != nil {
				return store.Book{}, &op, fmt.Errorf("tags saved, but embedding Audible cover failed: %w", embErr)
			}
			// Refresh file_size/file_mtime and has_cover after embedding cover.
			if refreshed, getErr := s.store.GetBook(ctx, book.ForgeID); getErr == nil {
				if st, statErr := os.Stat(filePath); statErr == nil {
					refreshed.FileSize = st.Size()
					refreshed.FileMtime = st.ModTime().Unix()
				}
				hc := true
				refreshed.HasCover = &hc
				refreshed.CoverURL = coverURL
				refreshed.UseAudibleCover = false
				_, _ = s.store.UpdateBook(ctx, refreshed)
			}
		}

		// Ensure .forge_id sidecar remains in place alongside the library file.
		_ = identity.WriteSidecar(filepath.Dir(filePath), book.ForgeID)

		updated, err := s.store.GetBook(ctx, book.ForgeID)
		if err != nil {
			return store.Book{}, &op, err
		}
		s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: book.ForgeID})
		s.bus.Publish(jobs.Event{Type: jobs.EventOperationRecorded, ForgeID: book.ForgeID})
		return updated, &op, nil
	}

	// Incoming / non-shelved books: stage all metadata edits in SQLite only (no audio file writes yet).
	book.Author = author
	book.Title = title
	book.Subtitle = subtitle
	book.Series = series
	book.SeriesIndex = seriesIndex
	book.Narrator = narrator
	book.Year = yearPtr
	book.Genre = genre
	book.Publisher = publisher
	book.Language = language
	book.AudibleASIN = asin
	book.Comment = comment
	if coverURL != "" {
		book.CoverURL = coverURL
	}
	book.UseAudibleCover = req.UseAudibleCover && book.CoverURL != ""
	if req.PreserveBitrate != nil {
		book.PreserveBitrate = *req.PreserveBitrate
	}
	if req.ShelfSuffix != nil {
		book.ShelfSuffix = pipeline.FormatShelfSuffix(*req.ShelfSuffix)
	}
	if req.MatchConfidence != nil {
		c := *req.MatchConfidence
		book.MatchConfidence = &c
	}
	// If the user explicitly confirmed/edited metadata, clear stale runtime warning
	// unless an explicit runtime warning was passed and the user did NOT mark it ready.
	if req.IncludeInRun != nil {
		book.IncludeInRun = *req.IncludeInRun
	}
	if book.IncludeInRun {
		book.RuntimeWarning = ""
	} else {
		book.RuntimeWarning = strings.TrimSpace(req.RuntimeWarning)
	}

	// Pre-conversion duplicate & shelf-folder collision check: never silently queue
	// an incoming book that matches an existing Library copy or occupies its folder.
	if dupID, _, collided := s.pipeline.DetectIncomingCollision(ctx, book); collided {
		book.DuplicateOf = dupID
		book.IncludeInRun = false
	} else {
		book.DuplicateOf = ""
	}

	updated, err := s.store.UpdateBook(ctx, book)
	if err != nil {
		return store.Book{}, nil, err
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: book.ForgeID})
	return updated, nil, nil
}

func (s *Server) searchAudibleForBook(ctx context.Context, forgeID string, req AudibleSearchRequest) (AudibleSearchResponse, error) {
	book, err := s.store.GetBook(ctx, forgeID)
	if err != nil {
		return AudibleSearchResponse{}, err
	}
	if s.audible == nil {
		return AudibleSearchResponse{}, errors.New("audible client is disabled in config")
	}

	region := strings.ToLower(strings.TrimSpace(req.Region))
	if region == "" {
		region = s.cfg.Audible.Region
	}
	if _, ok := audible.NormalizeRegion(region); !ok {
		region = audible.RegionUS
	}

	asin := strings.ToUpper(strings.TrimSpace(req.ASIN))
	title := strings.TrimSpace(req.Title)
	author := strings.TrimSpace(req.Author)

	opts := audible.LookupOptions{
		Locale: region,
		Limit:  10,
	}

	if asin != "" {
		prod, _, err := s.audible.LookupASIN(ctx, asin, opts)
		if err != nil {
			return AudibleSearchResponse{}, err
		}
		ranked := audible.RankCandidates(title, author, asin, book.DurationSec, []audible.Product{prod})
		return AudibleSearchResponse{
			QueryMode:  "asin",
			Region:     region,
			Candidates: ranked,
		}, nil
	}

	query := strings.TrimSpace(title + " " + author)
	if query == "" {
		return AudibleSearchResponse{}, errors.New("enter a Title, Author, or ASIN to search Audible")
	}
	products, _, err := s.audible.Search(ctx, query, opts)
	if err != nil {
		return AudibleSearchResponse{}, err
	}
	ranked := audible.RankCandidates(title, author, "", book.DurationSec, products)
	return AudibleSearchResponse{
		QueryMode:  "search",
		Region:     region,
		Candidates: ranked,
	}, nil
}

// resolveBookAudioFile returns a readable audio file path for book (handles both
// single-file books and multi-track incoming folders by picking the first sorted audio track).
func (s *Server) resolveBookAudioFile(book store.Book) (string, error) {
	p, err := s.resolveBookFilePath(book)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return p, nil
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		return "", err
	}
	var audioFiles []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		full := filepath.Join(p, e.Name())
		if pipeline.IsInProgress(full) || !pipeline.IsAudioFile(full) {
			continue
		}
		audioFiles = append(audioFiles, full)
	}
	if len(audioFiles) == 0 {
		return "", fmt.Errorf("no audio file found in folder %q", p)
	}
	sort.Slice(audioFiles, func(i, j int) bool {
		return pipeline.NaturalLess(audioFiles[i], audioFiles[j])
	})
	return audioFiles[0], nil
}

func parseOptionalYear(raw string) (*int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	y, err := strconv.Atoi(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid year %q", raw)
	}
	return &y, nil
}
