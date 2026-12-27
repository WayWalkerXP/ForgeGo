package api

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

const duplicatesPageSize = 50

type dupTierChipVM struct {
	Key     string
	Label   string
	Count   int
	Tooltip string
	Active  bool
}

type dupMemberCardVM struct {
	ForgeID         string
	ShortID         string
	Title           string
	Author          string
	Narrator        string
	SeriesDisplay   string
	AudibleASIN     string
	FormatCodec     string
	AudioDisplay    string
	ChapterDisplay  string
	DurationDisplay string
	DeltaDisplay    string
	DeltaClass      string
	SizeDisplay     string
	RelativePath    string
	HasCover        bool
	IsRecommended   bool
	RecommendReason string
}

type dupGroupCardVM struct {
	ID              int64
	TierLabel       string
	TierClass       string
	MatchReason     string
	ConfidencePct   int
	ConfidenceClass string
	MemberCount     int
	RecommendReason string
	RuntimeNote     string
	RuntimeClass    string
	Members         []dupMemberCardVM
}

type dupScanStatusVM struct {
	HasScanned    bool
	ScanRunning   bool
	LastScanLabel string
	TotalGroups   int
}

type libraryDuplicatesVM struct {
	ActiveTier string // "all" | "exact" | "fuzzy"
	Search     string
	Counts     store.DuplicateCounts
	Chips      []dupTierChipVM
	ScanStatus dupScanStatusVM
	Groups     []dupGroupCardVM
}

func normalizeDuplicateTierFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "exact":
		return "exact"
	case "fuzzy":
		return "fuzzy"
	default:
		return "all"
	}
}

func buildDuplicateTierChips(counts store.DuplicateCounts, activeTier string) []dupTierChipVM {
	return []dupTierChipVM{
		{
			Key:     "all",
			Label:   "All",
			Count:   counts.TotalOpen,
			Tooltip: "All open duplicate candidate groups across both tiers",
			Active:  activeTier == "all",
		},
		{
			Key:     "exact",
			Label:   "Exact / ASIN",
			Count:   counts.ExactOpen,
			Tooltip: "Tier 1 deterministic matches (identical fingerprint, matching ASIN, or exact Author + Title)",
			Active:  activeTier == "exact",
		},
		{
			Key:     "fuzzy",
			Label:   "Fuzzy",
			Count:   counts.FuzzyOpen,
			Tooltip: "Tier 2 normalized/fuzzy title + author matches weighted by runtime delta",
			Active:  activeTier == "fuzzy",
		},
	}
}

func (s *Server) loadDuplicateScanStatus(ctx context.Context, counts store.DuplicateCounts) dupScanStatusVM {
	status := dupScanStatusVM{
		TotalGroups: counts.TotalOpen,
	}

	if active, err := s.store.ListJobs(ctx, store.JobFilter{Type: store.JobTypeLibraryDuplicateScan, Limit: 5}); err == nil {
		for _, j := range active {
			if j.Status == store.JobStatusRunning || j.Status == store.JobStatusQueued {
				status.ScanRunning = true
			}
			if j.Status == store.JobStatusDone && j.FinishedAt != nil && !status.HasScanned {
				status.HasScanned = true
				status.LastScanLabel = j.FinishedAt.UTC().Format("2006-01-02 15:04 UTC")
			}
		}
	}
	if !status.HasScanned && counts.LastUpdatedAt != nil {
		status.HasScanned = true
		status.LastScanLabel = counts.LastUpdatedAt.UTC().Format("2006-01-02 15:04 UTC")
	}
	return status
}

func formatFormatCodecFromBook(b store.Book) string {
	fmtUpper := strings.ToUpper(strings.TrimSpace(b.Format))
	if fmtUpper == "" {
		fmtUpper = "AUDIO"
	}
	codec := ""
	switch strings.ToLower(strings.TrimSpace(b.Format)) {
	case "m4b", "m4a":
		codec = "AAC"
	case "mp3":
		codec = "MP3"
	case "flac":
		codec = "FLAC"
	case "opus":
		codec = "OPUS"
	case "ogg":
		codec = "Vorbis"
	}
	label := fmtUpper
	if codec != "" && codec != fmtUpper {
		label = fmt.Sprintf("%s (%s)", fmtUpper, codec)
	}
	if b.TrackCount != nil && *b.TrackCount > 1 {
		label = fmt.Sprintf("%s · %d files", label, *b.TrackCount)
	}
	return label
}

func buildDuplicateGroupCardVMs(groups []store.DuplicateGroup) []dupGroupCardVM {
	out := make([]dupGroupCardVM, 0, len(groups))
	for _, g := range groups {
		tierLabel, tierClass := formatDuplicateTierBadge(g.MatchTier)
		confPct := int(math.Round(g.Confidence * 100.0))

		maxAbsDelta := 0.0
		hasAnyDurDelta := false
		members := make([]dupMemberCardVM, 0, len(g.Members))
		for _, m := range g.Members {
			b := m.Book
			seriesDisp := strings.TrimSpace(b.Series)
			if seriesDisp != "" && strings.TrimSpace(b.SeriesIndex) != "" {
				seriesDisp = fmt.Sprintf("%s #%s", seriesDisp, strings.TrimSpace(b.SeriesIndex))
			}

			chDisp := "—"
			if b.ChapterCount != nil {
				chDisp = fmt.Sprintf("%d ch", *b.ChapterCount)
			}

			deltaDisp := "baseline"
			deltaClass := "badge-shelved"
			if !m.IsRecommended {
				if b.DurationSec > 0 && len(g.Members) > 0 && g.Members[0].Book.DurationSec > 0 {
					hasAnyDurDelta = true
					absD := math.Abs(m.DurationDeltaPct)
					if absD > maxAbsDelta {
						maxAbsDelta = absD
					}
					sign := "+"
					if m.DurationDeltaPct < 0 {
						sign = ""
					}
					deltaDisp = fmt.Sprintf("%s%.1f%% Δ", sign, m.DurationDeltaPct)
					switch {
					case absD <= pipeline.DupSameRecordingMaxDeltaPct:
						deltaClass = "badge-done"
					case absD <= pipeline.DupModerateDeltaMaxPct:
						deltaClass = "badge-pending"
					default:
						deltaClass = "badge-warn"
					}
				} else {
					deltaDisp = "n/a"
					deltaClass = "badge-subtle"
				}
			}

			hasCover := b.HasCover == nil || *b.HasCover
			recReason := ""
			if m.IsRecommended {
				recReason = g.RecommendReason
			}
			members = append(members, dupMemberCardVM{
				ForgeID:         b.ForgeID,
				ShortID:         shortID(b.ForgeID),
				Title:           bookDisplayName(b),
				Author:          strings.TrimSpace(b.Author),
				Narrator:        strings.TrimSpace(b.Narrator),
				SeriesDisplay:   seriesDisp,
				AudibleASIN:     strings.TrimSpace(b.AudibleASIN),
				FormatCodec:     formatFormatCodecFromBook(b),
				AudioDisplay:    formatAudioStream(b.BitrateKbps, b.Channels),
				ChapterDisplay:  chDisp,
				DurationDisplay: formatDuration(b.DurationSec),
				DeltaDisplay:    deltaDisp,
				DeltaClass:      deltaClass,
				SizeDisplay:     formatBytes(b.FileSize),
				RelativePath:    b.RelativePath,
				HasCover:        hasCover,
				IsRecommended:   m.IsRecommended,
				RecommendReason: recReason,
			})
		}

		runtimeNote := ""
		runtimeClass := ""
		if hasAnyDurDelta {
			switch {
			case maxAbsDelta <= pipeline.DupSameRecordingMaxDeltaPct:
				runtimeNote = fmt.Sprintf("Same runtime (≤%.1f%% Δ)", maxAbsDelta)
				runtimeClass = "badge-done"
			case maxAbsDelta > pipeline.DupModerateDeltaMaxPct:
				runtimeNote = fmt.Sprintf("⚠ %.1f%% runtime Δ — check abridged / narrator / omnibus", maxAbsDelta)
				runtimeClass = "badge-warn"
			default:
				runtimeNote = fmt.Sprintf("%.1f%% runtime Δ", maxAbsDelta)
				runtimeClass = "badge-pending"
			}
		}

		out = append(out, dupGroupCardVM{
			ID:              g.ID,
			TierLabel:       tierLabel,
			TierClass:       tierClass,
			MatchReason:     g.MatchReason,
			ConfidencePct:   confPct,
			ConfidenceClass: confidenceClass(g.Confidence),
			MemberCount:     len(members),
			RecommendReason: g.RecommendReason,
			RuntimeNote:     runtimeNote,
			RuntimeClass:    runtimeClass,
			Members:         members,
		})
	}
	return out
}

func formatDuplicateTierBadge(t store.DuplicateMatchTier) (label, class string) {
	switch t {
	case store.DupTierExactFingerprint:
		return "Fingerprint", "badge-done"
	case store.DupTierExactASIN:
		return "ASIN Match", "badge-done"
	case store.DupTierExactAuthorTitle:
		return "Exact Title", "badge-running"
	default:
		return "Fuzzy", "badge-pending"
	}
}

func (s *Server) queryLibraryDuplicatesVM(ctx context.Context, tier, search string, requestedPage int) (*libraryDuplicatesVM, pagerVM) {
	counts, _ := s.store.CountDuplicateGroups(ctx)
	scanStatus := s.loadDuplicateScanStatus(ctx, counts)

	_, matchedCount, _ := s.store.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{
		Tier:   tier,
		Search: search,
		Limit:  1,
	})
	filtered := strings.TrimSpace(search) != "" || tier != "all"
	pager, offset := buildPagerVM(requestedPage, duplicatesPageSize, matchedCount, counts.TotalOpen, filtered, "group", "groups", "")

	groups, _, err := s.store.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{
		Tier:   tier,
		Search: search,
		Limit:  duplicatesPageSize,
		Offset: offset,
	})
	if err != nil {
		s.logger.Warn("failed listing duplicate groups", "err", err)
	}

	vm := &libraryDuplicatesVM{
		ActiveTier: tier,
		Search:     search,
		Counts:     counts,
		Chips:      buildDuplicateTierChips(counts, tier),
		ScanStatus: scanStatus,
		Groups:     buildDuplicateGroupCardVMs(groups),
	}
	return vm, pager
}

func (s *Server) buildLibraryDuplicatesPageVM(r *http.Request) pageVM {
	ctx := r.Context()
	tier := normalizeDuplicateTierFilter(r.URL.Query().Get("tier"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	page := parsePageParam(r)

	counts := s.loadNavCounts(ctx)
	dupVM, pager := s.queryLibraryDuplicatesVM(ctx, tier, q, page)

	return pageVM{
		Title:         "Library",
		ActiveTab:     "library",
		Counts:        counts,
		Search:        q,
		LibraryLens:   "duplicates",
		LibraryLenses: buildLibraryLenses("duplicates"),
		Pager:         pager,
		ShownCount:    len(dupVM.Groups),
		TotalTabCount: counts.LibraryBooks,
		CountSummary:  pager.SummaryText,
		Duplicates:    dupVM,
	}
}

// --- REST JSON API handlers for Stage 4A ---

func (s *Server) handleListLibraryDuplicatesAPI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tier := normalizeDuplicateTierFilter(r.URL.Query().Get("tier"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := parseIntQuery(r, "limit", duplicatesPageSize)
	offset := parseIntQuery(r, "offset", 0)

	counts, err := s.store.CountDuplicateGroups(ctx)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed counting duplicate groups: "+err.Error())
		return
	}
	groups, matched, err := s.store.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{
		Tier:   tier,
		Search: q,
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	if groups == nil {
		groups = []store.DuplicateGroup{}
	}
	scanStatus := s.loadDuplicateScanStatus(ctx, counts)

	var lastScanAt *time.Time
	if counts.LastUpdatedAt != nil {
		lastScanAt = counts.LastUpdatedAt
	}
	if doneJobs, jErr := s.store.ListJobs(ctx, store.JobFilter{Type: store.JobTypeLibraryDuplicateScan, Status: store.JobStatusDone, Limit: 1}); jErr == nil && len(doneJobs) > 0 && doneJobs[0].FinishedAt != nil {
		lastScanAt = doneJobs[0].FinishedAt
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"summary": map[string]any{
			"total_groups": counts.TotalOpen,
			"exact_groups": counts.ExactOpen,
			"fuzzy_groups": counts.FuzzyOpen,
			"scan_running": scanStatus.ScanRunning,
			"last_scan_at": lastScanAt,
		},
		"tier":          tier,
		"matched_total": matched,
		"count":         len(groups),
		"groups":        groups,
	})
}

func (s *Server) handleEnqueueLibraryDuplicateScanAPI(w http.ResponseWriter, r *http.Request) {
	job, alreadyRunning, err := s.enqueueLibraryDuplicateScan(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"job":             job,
		"already_running": alreadyRunning,
	})
}

func (s *Server) enqueueLibraryDuplicateScan(ctx context.Context) (store.Job, bool, error) {
	if existing, err := s.store.ListJobs(ctx, store.JobFilter{Type: store.JobTypeLibraryDuplicateScan, Limit: 5}); err == nil {
		for _, j := range existing {
			if j.Status == store.JobStatusRunning || j.Status == store.JobStatusQueued {
				return j, true, nil
			}
		}
	}

	job, _, err := s.runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeLibraryDuplicateScan,
		Fn: func(runCtx context.Context, report jobs.ProgressReporter) error {
			report(2)
			summary, scanErr := s.pipeline.ScanLibraryDuplicates(runCtx, func(pct float64, stage string) {
				jobs.ReportItemProgress(runCtx, jobs.ItemProgress{
					BookIndex: 1,
					BookTotal: 1,
					BookTitle: stage,
					Percent:   pct,
				})
				report(pct)
			})
			if scanErr != nil {
				return scanErr
			}
			report(100)
			s.logger.Info("library duplicate scan completed",
				"shelved_scanned", summary.ShelvedScanned,
				"total_groups", summary.TotalGroups,
				"exact_groups", summary.ExactGroups,
				"fuzzy_groups", summary.FuzzyGroups,
			)
			s.bus.Publish(jobs.Event{
				Type: jobs.EventBookUpdated,
				Payload: map[string]any{
					"source":       "library_duplicate_scan",
					"total_groups": summary.TotalGroups,
				},
			})
			return nil
		},
	})
	return job, false, err
}

// --- HTMX UI handlers for Stage 4A ---

func (s *Server) handleLibraryDuplicatesListUI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tier := normalizeDuplicateTierFilter(r.URL.Query().Get("tier"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	page := parsePageParam(r)

	dupVM, pager := s.queryLibraryDuplicatesVM(ctx, tier, q, page)

	var out bytes.Buffer
	if err := s.templates.ExecuteTemplate(&out, "duplicates_groups_list", dupVM); err != nil {
		s.logger.Error("template render failed", "template", "duplicates_groups_list", "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	s.writeTablePagerOOB(&out, pager)
	out.WriteString(`<div id="duplicates-tier-chips" class="health-chips-bar" hx-swap-oob="outerHTML">`)
	_ = s.templates.ExecuteTemplate(&out, "duplicates_tier_chips_inner", dupVM.Chips)
	out.WriteString(`</div>`)
	out.WriteString(`<span id="duplicates-scan-status" class="muted" style="font-size:11px;" hx-swap-oob="outerHTML">`)
	_ = s.templates.ExecuteTemplate(&out, "duplicates_scan_status_inner", dupVM.ScanStatus)
	out.WriteString(`</span>`)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleLibraryDuplicatesScanUI(w http.ResponseWriter, r *http.Request) {
	job, alreadyRunning, err := s.enqueueLibraryDuplicateScan(r.Context())
	if err != nil {
		s.renderNotice(w, true, "Failed to start duplicate scan: "+err.Error())
		return
	}

	msg := fmt.Sprintf("Queued library duplicate scan job #%d (read-only analysis)", job.ID)
	if alreadyRunning {
		msg = fmt.Sprintf("Library duplicate scan job #%d is already running", job.ID)
	}

	var out bytes.Buffer
	fmt.Fprintf(&out, `<div class="notice notice-ok">%s</div>`, template.HTMLEscapeString(msg))
	writeNavPillsOOB(&out, s.loadNavCounts(r.Context()))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}
