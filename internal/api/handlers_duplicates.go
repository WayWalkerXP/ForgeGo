package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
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
	IsDramatized    bool
	IsRecommended   bool
	RecommendReason string
}

type dupGroupCardVM struct {
	ID                int64
	WinnerID          string
	TierLabel         string
	TierClass         string
	MatchReason       string
	ConfidencePct     int
	ConfidenceClass   string
	MemberCount       int
	RecommendReason   string
	RuntimeNote       string
	RuntimeClass      string
	DramatizedWarning string
	Members           []dupMemberCardVM
}

type dupIgnoredPairVM struct {
	BookIDA        string
	BookIDB        string
	BookA          dupMemberCardVM
	BookB          dupMemberCardVM
	ReasonCategory string
	ReasonLabel    string
	ReasonNote     string
	IgnoredAt      string
}

type dupIgnoreModalVM struct {
	GroupID           int64
	LoserID           string
	ActiveTier        string
	Search            string
	Page              int
	TierLabel         string
	ConfidencePct     int
	DramatizedWarning string
	PairCount         int
	IsAllGroup        bool
	TargetMember      *dupMemberCardVM
	Members           []dupMemberCardVM
	Presets           []store.IgnoredReasonPreset
}

type dupScanStatusVM struct {
	HasScanned    bool
	ScanRunning   bool
	LastScanLabel string
	TotalGroups   int
}

type dupTransplantModalVM struct {
	GroupID          int64
	ActiveTier       string
	Search           string
	Winner           dupMemberCardVM
	Loser            dupMemberCardVM
	DefaultPullCover bool
	Rows             []archiveCompareRowVM
}

type libraryDuplicatesVM struct {
	ActiveTier   string // "all" | "exact" | "fuzzy" | "ignored"
	Search       string
	Counts       store.DuplicateCounts
	IgnoredCount int
	Chips        []dupTierChipVM
	ScanStatus   dupScanStatusVM
	Groups       []dupGroupCardVM
	IgnoredPairs []dupIgnoredPairVM
}

func normalizeDuplicateTierFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "exact":
		return "exact"
	case "fuzzy":
		return "fuzzy"
	case "ignored":
		return "ignored"
	default:
		return "all"
	}
}

func buildDuplicateTierChips(counts store.DuplicateCounts, ignoredCount int, activeTier string) []dupTierChipVM {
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
		{
			Key:     "ignored",
			Label:   "Ignored",
			Count:   ignoredCount,
			Tooltip: "Pairs explicitly marked Not Duplicates (excluded from future duplicate scans)",
			Active:  activeTier == "ignored",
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

func buildSingleDupMemberCardVM(b store.Book) dupMemberCardVM {
	seriesDisp := strings.TrimSpace(b.Series)
	if seriesDisp != "" && strings.TrimSpace(b.SeriesIndex) != "" {
		seriesDisp = fmt.Sprintf("%s #%s", seriesDisp, strings.TrimSpace(b.SeriesIndex))
	}
	chDisp := "—"
	if b.ChapterCount != nil {
		chDisp = fmt.Sprintf("%d ch", *b.ChapterCount)
	}
	return dupMemberCardVM{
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
		SizeDisplay:     formatBytes(b.FileSize),
		RelativePath:    b.RelativePath,
		HasCover:        b.HasCover == nil || *b.HasCover,
		IsDramatized:    pipeline.IsDramatizedEdition(b),
	}
}

func buildDuplicateGroupCardVMs(groups []store.DuplicateGroup) []dupGroupCardVM {
	out := make([]dupGroupCardVM, 0, len(groups))
	for _, g := range groups {
		tierLabel, tierClass := formatDuplicateTierBadge(g.MatchTier)
		confPct := int(math.Round(g.Confidence * 100.0))

		winnerID := g.RecommendedBookID
		if winnerID == "" && len(g.Members) > 0 {
			winnerID = g.Members[0].Book.ForgeID
		}

		maxAbsDelta := 0.0
		hasAnyDurDelta := false
		members := make([]dupMemberCardVM, 0, len(g.Members))
		memberBooks := make([]store.Book, 0, len(g.Members))
		for _, m := range g.Members {
			b := m.Book
			memberBooks = append(memberBooks, b)
			card := buildSingleDupMemberCardVM(b)
			card.IsRecommended = m.IsRecommended
			card.DeltaDisplay = "baseline"
			card.DeltaClass = "badge-shelved"
			if m.IsRecommended {
				card.RecommendReason = g.RecommendReason
			} else if b.DurationSec > 0 && len(g.Members) > 0 && g.Members[0].Book.DurationSec > 0 {
				hasAnyDurDelta = true
				absD := math.Abs(m.DurationDeltaPct)
				if absD > maxAbsDelta {
					maxAbsDelta = absD
				}
				sign := "+"
				if m.DurationDeltaPct < 0 {
					sign = ""
				}
				card.DeltaDisplay = fmt.Sprintf("%s%.1f%% Δ", sign, m.DurationDeltaPct)
				switch {
				case absD <= pipeline.DupSameRecordingMaxDeltaPct:
					card.DeltaClass = "badge-done"
				case absD <= pipeline.DupModerateDeltaMaxPct:
					card.DeltaClass = "badge-pending"
				default:
					card.DeltaClass = "badge-warn"
				}
			} else {
				card.DeltaDisplay = "n/a"
				card.DeltaClass = "badge-subtle"
			}
			members = append(members, card)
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

		dramWarning := ""
		if pipeline.HasMixedDramatizedAndStandard(memberBooks) {
			dramWarning = "DRAMATIZED / FULL CAST VS STANDARD"
		}

		out = append(out, dupGroupCardVM{
			ID:                g.ID,
			WinnerID:          winnerID,
			TierLabel:         tierLabel,
			TierClass:         tierClass,
			MatchReason:       g.MatchReason,
			ConfidencePct:     confPct,
			ConfidenceClass:   confidenceClass(g.Confidence),
			MemberCount:       len(members),
			RecommendReason:   g.RecommendReason,
			RuntimeNote:       runtimeNote,
			RuntimeClass:      runtimeClass,
			DramatizedWarning: dramWarning,
			Members:           members,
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
	ignoredCount, _ := s.store.CountIgnoredDuplicatePairs(ctx)
	scanStatus := s.loadDuplicateScanStatus(ctx, counts)

	vm := &libraryDuplicatesVM{
		ActiveTier:   tier,
		Search:       search,
		Counts:       counts,
		IgnoredCount: ignoredCount,
		Chips:        buildDuplicateTierChips(counts, ignoredCount, tier),
		ScanStatus:   scanStatus,
	}

	if tier == "ignored" {
		_, matchedCount, _ := s.store.ListIgnoredDuplicatePairDetails(ctx, search, 1, 0)
		filtered := strings.TrimSpace(search) != ""
		pager, offset := buildPagerVM(requestedPage, duplicatesPageSize, matchedCount, ignoredCount, filtered, "ignored pair", "ignored pairs", "")
		details, _, err := s.store.ListIgnoredDuplicatePairDetails(ctx, search, duplicatesPageSize, offset)
		if err != nil {
			s.logger.Warn("failed listing ignored duplicate pairs", "err", err)
		}
		pairs := make([]dupIgnoredPairVM, 0, len(details))
		for _, d := range details {
			pairs = append(pairs, dupIgnoredPairVM{
				BookIDA:        d.BookIDA,
				BookIDB:        d.BookIDB,
				BookA:          buildSingleDupMemberCardVM(d.BookA),
				BookB:          buildSingleDupMemberCardVM(d.BookB),
				ReasonCategory: d.ReasonCategory,
				ReasonLabel:    store.IgnoredReasonCategoryLabel(d.ReasonCategory),
				ReasonNote:     d.ReasonNote,
				IgnoredAt:      d.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"),
			})
		}
		vm.IgnoredPairs = pairs
		return vm, pager
	}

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
	vm.Groups = buildDuplicateGroupCardVMs(groups)
	return vm, pager
}

func (s *Server) buildLibraryDuplicatesPageVM(r *http.Request) pageVM {
	ctx := r.Context()
	tier := normalizeDuplicateTierFilter(r.URL.Query().Get("tier"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	page := parsePageParam(r)

	counts := s.loadNavCounts(ctx)
	dupVM, pager := s.queryLibraryDuplicatesVM(ctx, tier, q, page)

	shown := len(dupVM.Groups)
	if tier == "ignored" {
		shown = len(dupVM.IgnoredPairs)
	}

	return pageVM{
		Title:         "Library",
		ActiveTab:     "library",
		Counts:        counts,
		Search:        q,
		LibraryLens:   "duplicates",
		LibraryLenses: buildLibraryLenses("duplicates"),
		Pager:         pager,
		ShownCount:    shown,
		TotalTabCount: counts.LibraryBooks,
		CountSummary:  pager.SummaryText,
		Duplicates:    dupVM,
	}
}

// --- REST JSON API handlers for Stage 4A & 4B ---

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
	ignoredCount, _ := s.store.CountIgnoredDuplicatePairs(ctx)
	scanStatus := s.loadDuplicateScanStatus(ctx, counts)

	var lastScanAt *time.Time
	if counts.LastUpdatedAt != nil {
		lastScanAt = counts.LastUpdatedAt
	}
	if doneJobs, jErr := s.store.ListJobs(ctx, store.JobFilter{Type: store.JobTypeLibraryDuplicateScan, Status: store.JobStatusDone, Limit: 1}); jErr == nil && len(doneJobs) > 0 && doneJobs[0].FinishedAt != nil {
		lastScanAt = doneJobs[0].FinishedAt
	}

	summary := map[string]any{
		"total_groups":  counts.TotalOpen,
		"exact_groups":  counts.ExactOpen,
		"fuzzy_groups":  counts.FuzzyOpen,
		"ignored_pairs": ignoredCount,
		"scan_running":  scanStatus.ScanRunning,
		"last_scan_at":  lastScanAt,
	}

	if tier == "ignored" {
		pairs, matched, listErr := s.store.ListIgnoredDuplicatePairDetails(ctx, q, limit, offset)
		if listErr != nil {
			writeAPIError(w, http.StatusInternalServerError, listErr.Error())
			return
		}
		if pairs == nil {
			pairs = []store.IgnoredDuplicatePairDetail{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"summary":       summary,
			"tier":          tier,
			"matched_total": matched,
			"count":         len(pairs),
			"ignored_pairs": pairs,
		})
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

	writeJSON(w, http.StatusOK, map[string]any{
		"summary":       summary,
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

func (s *Server) handleMoveDuplicateLoserAPI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	var payload struct {
		WinnerID string `json:"winner_id"`
		LoserID  string `json:"loser_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&payload); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	res, err := s.pipeline.MoveDuplicateLoserToHolding(r.Context(), groupID, payload.WinnerID, payload.LoserID)
	if err != nil {
		writeDuplicateDispositionError(w, err)
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: res.Winner.ForgeID})
	s.bus.Publish(jobs.Event{Type: jobs.EventOperationRecorded, ForgeID: res.Winner.ForgeID})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteDuplicateLoserAPI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	var payload struct {
		WinnerID string `json:"winner_id"`
		LoserID  string `json:"loser_id"`
		Confirm  bool   `json:"confirm"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&payload); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if !payload.Confirm {
		writeAPIError(w, http.StatusBadRequest, "explicit confirmation (confirm=true) is required for permanent deletion")
		return
	}
	s.cancelActiveBookJobs(r.Context(), payload.LoserID)
	res, err := s.pipeline.DeleteDuplicateLoser(r.Context(), groupID, payload.WinnerID, payload.LoserID)
	if err != nil {
		writeDuplicateDispositionError(w, err)
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: payload.LoserID})
	s.bus.Publish(jobs.Event{Type: jobs.EventOperationRecorded, ForgeID: payload.WinnerID})
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted_forge_id": res.Book.ForgeID,
		"deleted_path":     res.DeletedPath,
		"was_folder":       res.WasFolder,
	})
}

func (s *Server) handleTransplantDuplicateAPI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req pipeline.TransplantDuplicateRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	req.GroupID = groupID
	res, err := s.pipeline.TransplantDuplicateAndDispose(r.Context(), req)
	if err != nil {
		writeDuplicateDispositionError(w, err)
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: res.Winner.ForgeID})
	s.bus.Publish(jobs.Event{Type: jobs.EventOperationRecorded, ForgeID: res.Winner.ForgeID})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleRecommendDuplicateAPI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	var payload struct {
		WinnerID string `json:"winner_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&payload); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := s.pipeline.SwapDuplicateGroupRecommended(r.Context(), groupID, payload.WinnerID); err != nil {
		writeDuplicateDispositionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"group_id": groupID, "recommended_book_id": payload.WinnerID})
}

func (s *Server) handleIgnoreDuplicateAPI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	var payload struct {
		LoserID        string `json:"loser_id"`
		BookIDA        string `json:"book_id_a"`
		BookIDB        string `json:"book_id_b"`
		ReasonCategory string `json:"reason_category"`
		ReasonNote     string `json:"reason_note"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}

	var added int
	switch {
	case strings.TrimSpace(payload.BookIDA) != "" && strings.TrimSpace(payload.BookIDB) != "":
		if err := s.pipeline.IgnoreDuplicatePairWithRationale(r.Context(), groupID, payload.BookIDA, payload.BookIDB, payload.ReasonCategory, payload.ReasonNote); err != nil {
			writeDuplicateDispositionError(w, err)
			return
		}
		added = 1
	case strings.TrimSpace(payload.LoserID) != "":
		added, err = s.pipeline.IgnoreDuplicateMemberWithRationale(r.Context(), groupID, payload.LoserID, payload.ReasonCategory, payload.ReasonNote)
		if err != nil {
			writeDuplicateDispositionError(w, err)
			return
		}
	default:
		added, err = s.pipeline.IgnoreDuplicateGroupWithRationale(r.Context(), groupID, payload.ReasonCategory, payload.ReasonNote)
		if err != nil {
			writeDuplicateDispositionError(w, err)
			return
		}
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	writeJSON(w, http.StatusOK, map[string]any{
		"group_id":            groupID,
		"ignored_pairs_added": added,
		"reason_category":     store.NormalizeIgnoredReasonCategory(payload.ReasonCategory),
		"reason_note":         strings.TrimSpace(payload.ReasonNote),
	})
}

func (s *Server) handleExportIgnoredDuplicatesAPI(w http.ResponseWriter, r *http.Request) {
	records, err := s.store.ListIgnoredDuplicatePairsForExport(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}

	type exportRow struct {
		BookIDA        string          `json:"book_id_a"`
		BookIDB        string          `json:"book_id_b"`
		ReasonCategory string          `json:"reason_category"`
		ReasonLabel    string          `json:"reason_label,omitempty"`
		ReasonNote     string          `json:"reason_note"`
		CreatedAt      string          `json:"created_at"`
		Context        json.RawMessage `json:"context,omitempty"`
	}

	items := make([]exportRow, 0, len(records))
	for _, rec := range records {
		var rawCtx json.RawMessage
		trimmed := strings.TrimSpace(rec.ContextJSON)
		if trimmed != "" && json.Valid([]byte(trimmed)) {
			rawCtx = json.RawMessage(trimmed)
		}
		items = append(items, exportRow{
			BookIDA:        rec.BookIDA,
			BookIDB:        rec.BookIDB,
			ReasonCategory: rec.ReasonCategory,
			ReasonLabel:    store.IgnoredReasonCategoryLabel(rec.ReasonCategory),
			ReasonNote:     rec.ReasonNote,
			CreatedAt:      rec.CreatedAt.UTC().Format(time.RFC3339),
			Context:        rawCtx,
		})
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	download := strings.TrimSpace(r.URL.Query().Get("download")) == "1"

	if format == "json" {
		if download {
			w.Header().Set("Content-Disposition", `attachment; filename="forge-ignored-duplicates.json"`)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"count":       len(items),
			"exported_at": time.Now().UTC().Format(time.RFC3339),
			"items":       items,
		})
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	if download {
		w.Header().Set("Content-Disposition", `attachment; filename="forge-ignored-duplicates.jsonl"`)
	}
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, item := range items {
		_ = enc.Encode(item)
	}
}

func (s *Server) handleUnignoreDuplicateAPI(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		BookIDA string `json:"book_id_a"`
		BookIDB string `json:"book_id_b"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}
	if payload.BookIDA == "" {
		payload.BookIDA = r.URL.Query().Get("book_id_a")
	}
	if payload.BookIDB == "" {
		payload.BookIDB = r.URL.Query().Get("book_id_b")
	}
	if err := s.pipeline.UnignoreDuplicatePair(r.Context(), payload.BookIDA, payload.BookIDB); err != nil {
		writeDuplicateDispositionError(w, err)
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	writeJSON(w, http.StatusOK, map[string]any{"unignored": true})
}

func writeDuplicateDispositionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeAPIError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrInvalidInput), errors.Is(err, pipeline.ErrMissingCoreMetadata), errors.Is(err, pipeline.ErrPathOutsideRoots), errors.Is(err, pipeline.ErrShelfCollision):
		writeAPIError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, pipeline.ErrPermissionPreflight):
		writeAPIError(w, http.StatusForbidden, err.Error())
	default:
		writeAPIError(w, http.StatusInternalServerError, err.Error())
	}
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

// --- HTMX UI handlers for Stage 4A & 4B ---

func (s *Server) writeDuplicatesListResponse(w http.ResponseWriter, ctx context.Context, tier, q string, page int, toastErr bool, toastMsg string, oobContainer bool) {
	dupVM, pager := s.queryLibraryDuplicatesVM(ctx, tier, q, page)

	var out bytes.Buffer
	if oobContainer {
		out.WriteString(`<div id="duplicates-groups-container" hx-swap-oob="innerHTML">`)
		_ = s.templates.ExecuteTemplate(&out, "duplicates_groups_list", dupVM)
		out.WriteString(`</div>`)
	} else {
		if err := s.templates.ExecuteTemplate(&out, "duplicates_groups_list", dupVM); err != nil {
			s.logger.Error("template render failed", "template", "duplicates_groups_list", "err", err)
			http.Error(w, "template error", http.StatusInternalServerError)
			return
		}
	}
	s.writeTablePagerOOB(&out, pager)
	out.WriteString(`<div id="duplicates-tier-chips" class="health-chips-bar" hx-swap-oob="outerHTML">`)
	_ = s.templates.ExecuteTemplate(&out, "duplicates_tier_chips_inner", dupVM.Chips)
	out.WriteString(`</div>`)
	out.WriteString(`<span id="duplicates-scan-status" class="muted" style="font-size:11px;" hx-swap-oob="outerHTML">`)
	_ = s.templates.ExecuteTemplate(&out, "duplicates_scan_status_inner", dupVM.ScanStatus)
	out.WriteString(`</span>`)
	if toastMsg != "" {
		cls := "notice-ok"
		if toastErr {
			cls = "notice-err"
		}
		fmt.Fprintf(&out, `<div id="toast-area" hx-swap-oob="innerHTML"><div class="notice %s">%s</div></div>`, cls, template.HTMLEscapeString(toastMsg))
	}
	writeNavPillsOOB(&out, s.loadNavCounts(ctx))

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleLibraryDuplicatesListUI(w http.ResponseWriter, r *http.Request) {
	tier := normalizeDuplicateTierFilter(r.URL.Query().Get("tier"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	page := parsePageParam(r)
	s.writeDuplicatesListResponse(w, r.Context(), tier, q, page, false, "", false)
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

func (s *Server) handleMoveDuplicateLoserUI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	_ = r.ParseForm()
	winnerID := strings.TrimSpace(r.FormValue("winner_id"))
	loserID := strings.TrimSpace(r.FormValue("loser_id"))
	tier := normalizeDuplicateTierFilter(r.FormValue("tier"))
	q := strings.TrimSpace(r.FormValue("q"))
	page, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("page")))

	res, err := s.pipeline.MoveDuplicateLoserToHolding(r.Context(), groupID, winnerID, loserID)
	if err != nil {
		s.writeDuplicatesListResponse(w, r.Context(), tier, q, page, true, "Move to Holding failed: "+err.Error(), false)
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: res.Winner.ForgeID})
	s.bus.Publish(jobs.Event{Type: jobs.EventOperationRecorded, ForgeID: res.Winner.ForgeID})

	msg := fmt.Sprintf("Moved %q to Holding -> Duplicates (%s)", bookDisplayName(res.Loser), filepath.Base(res.HoldingPath))
	s.writeDuplicatesListResponse(w, r.Context(), tier, q, page, false, msg, false)
}

func (s *Server) handleTransplantDuplicateModalUI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	winnerID := strings.TrimSpace(r.URL.Query().Get("winner_id"))
	loserID := strings.TrimSpace(r.URL.Query().Get("loser_id"))
	tier := normalizeDuplicateTierFilter(r.URL.Query().Get("tier"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))

	winner, err := s.store.GetBook(r.Context(), winnerID)
	if err != nil {
		s.renderNotice(w, true, "Winner book not found: "+err.Error())
		return
	}
	loser, err := s.store.GetBook(r.Context(), loserID)
	if err != nil {
		s.renderNotice(w, true, "Other book not found: "+err.Error())
		return
	}

	fmtYear := func(y *int) string {
		if y == nil || *y <= 0 {
			return ""
		}
		return strconv.Itoa(*y)
	}
	fmtSeries := func(series, idx string) string {
		if series != "" && idx != "" {
			return fmt.Sprintf("%s #%s", series, idx)
		}
		return series
	}
	addRow := func(label, left, right string) archiveCompareRowVM {
		return archiveCompareRowVM{
			Label:   label,
			Left:    left,
			Right:   right,
			Changed: strings.TrimSpace(left) != strings.TrimSpace(right),
		}
	}

	rows := []archiveCompareRowVM{
		addRow("Author", winner.Author, loser.Author),
		addRow("Title", winner.Title, loser.Title),
		addRow("Subtitle", winner.Subtitle, loser.Subtitle),
		addRow("Series", fmtSeries(winner.Series, winner.SeriesIndex), fmtSeries(loser.Series, loser.SeriesIndex)),
		addRow("Narrator", winner.Narrator, loser.Narrator),
		addRow("Year", fmtYear(winner.Year), fmtYear(loser.Year)),
		addRow("Audible ASIN", winner.AudibleASIN, loser.AudibleASIN),
		addRow("Genre", winner.Genre, loser.Genre),
		addRow("Publisher", winner.Publisher, loser.Publisher),
		addRow("Language", winner.Language, loser.Language),
		addRow("Description", winner.Comment, loser.Comment),
	}

	defaultPullCover := (winner.HasCover == nil || !*winner.HasCover) && (loser.HasCover == nil || *loser.HasCover)

	s.renderTemplate(w, "library_duplicate_transplant_modal", dupTransplantModalVM{
		GroupID:          groupID,
		ActiveTier:       tier,
		Search:           q,
		Winner:           buildSingleDupMemberCardVM(winner),
		Loser:            buildSingleDupMemberCardVM(loser),
		DefaultPullCover: defaultPullCover,
		Rows:             rows,
	})
}

func (s *Server) handleTransplantDuplicateUI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	_ = r.ParseForm()
	tier := normalizeDuplicateTierFilter(r.FormValue("tier"))
	q := strings.TrimSpace(r.FormValue("q"))

	req := pipeline.TransplantDuplicateRequest{
		GroupID:                groupID,
		WinnerID:               strings.TrimSpace(r.FormValue("winner_id")),
		LoserID:                strings.TrimSpace(r.FormValue("loser_id")),
		PullMetadata:           r.FormValue("pull_metadata") == "true",
		OverwriteExisting:      r.FormValue("overwrite_existing") == "true",
		PullCover:              r.FormValue("pull_cover") == "true",
		DisposeAction:          strings.TrimSpace(r.FormValue("dispose_action")),
		ConfirmPermanentDelete: r.FormValue("confirm_permanent_delete") == "true",
	}

	res, err := s.pipeline.TransplantDuplicateAndDispose(r.Context(), req)
	if err != nil {
		w.Header().Set("HX-Retarget", "#transplant-modal-error")
		w.Header().Set("HX-Reswap", "innerHTML")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<div class="notice notice-err">%s</div>`, template.HTMLEscapeString(err.Error()))
		return
	}

	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: res.Winner.ForgeID})
	s.bus.Publish(jobs.Event{Type: jobs.EventOperationRecorded, ForgeID: res.Winner.ForgeID})

	msg := fmt.Sprintf("Updated %q and moved other copy to Holding -> Duplicates", bookDisplayName(res.Winner))
	if res.LoserDeleted {
		msg = fmt.Sprintf("Updated %q and permanently deleted other copy", bookDisplayName(res.Winner))
	}
	// Empty primary body clears #modal-root while OOB updates refresh #duplicates-groups-container, chips, pager, toast, and nav pills.
	s.writeDuplicatesListResponse(w, r.Context(), tier, q, 1, false, msg, true)
}

func (s *Server) handleRecommendDuplicateUI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	_ = r.ParseForm()
	winnerID := strings.TrimSpace(r.FormValue("winner_id"))
	tier := normalizeDuplicateTierFilter(r.FormValue("tier"))
	q := strings.TrimSpace(r.FormValue("q"))
	page, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("page")))

	if err := s.pipeline.SwapDuplicateGroupRecommended(r.Context(), groupID, winnerID); err != nil {
		s.writeDuplicatesListResponse(w, r.Context(), tier, q, page, true, "Could not swap Keep selection: "+err.Error(), false)
		return
	}
	s.writeDuplicatesListResponse(w, r.Context(), tier, q, page, false, "Updated Keep selection for duplicate group", false)
}

func (s *Server) handleIgnoreDuplicateModalUI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	loserID := strings.TrimSpace(r.URL.Query().Get("loser_id"))
	tier := normalizeDuplicateTierFilter(r.URL.Query().Get("tier"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	page := parsePageParam(r)

	group, err := s.store.GetDuplicateGroup(r.Context(), groupID)
	if err != nil {
		s.renderNotice(w, true, "Duplicate group not found: "+err.Error())
		return
	}
	if len(group.Members) < 2 {
		s.renderNotice(w, true, "Duplicate group no longer has multiple copies")
		return
	}

	tierLabel, _ := formatDuplicateTierBadge(group.MatchTier)
	members := make([]dupMemberCardVM, 0, len(group.Members))
	books := make([]store.Book, 0, len(group.Members))
	var targetMember *dupMemberCardVM
	for _, m := range group.Members {
		books = append(books, m.Book)
		card := buildSingleDupMemberCardVM(m.Book)
		card.IsRecommended = m.IsRecommended
		if loserID != "" && m.Book.ForgeID == loserID {
			copyCard := card
			targetMember = &copyCard
		}
		members = append(members, card)
	}

	pairCount := len(members) * (len(members) - 1) / 2
	isAllGroup := loserID == "" && len(members) > 2
	if loserID != "" {
		pairCount = len(members) - 1
	}

	dramWarning := ""
	if pipeline.HasMixedDramatizedAndStandard(books) {
		dramWarning = "DRAMATIZED / FULL CAST VS STANDARD"
	}

	s.renderTemplate(w, "library_duplicate_ignore_modal", dupIgnoreModalVM{
		GroupID:           group.ID,
		LoserID:           loserID,
		ActiveTier:        tier,
		Search:            q,
		Page:              page,
		TierLabel:         tierLabel,
		ConfidencePct:     int(math.Round(group.Confidence * 100.0)),
		DramatizedWarning: dramWarning,
		PairCount:         pairCount,
		IsAllGroup:        isAllGroup,
		TargetMember:      targetMember,
		Members:           members,
		Presets:           store.IgnoredReasonPresets(),
	})
}

func (s *Server) handleIgnoreDuplicateUI(w http.ResponseWriter, r *http.Request) {
	groupID, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	_ = r.ParseForm()
	loserID := strings.TrimSpace(r.FormValue("loser_id"))
	reasonCategory := strings.TrimSpace(r.FormValue("reason_category"))
	reasonNote := strings.TrimSpace(r.FormValue("reason_note"))
	fromModal := strings.TrimSpace(r.FormValue("from_modal")) == "true"
	tier := normalizeDuplicateTierFilter(r.FormValue("tier"))
	q := strings.TrimSpace(r.FormValue("q"))
	page, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("page")))
	if page < 1 {
		page = 1
	}

	var added int
	if loserID != "" {
		added, err = s.pipeline.IgnoreDuplicateMemberWithRationale(r.Context(), groupID, loserID, reasonCategory, reasonNote)
	} else {
		added, err = s.pipeline.IgnoreDuplicateGroupWithRationale(r.Context(), groupID, reasonCategory, reasonNote)
	}
	if err != nil {
		if fromModal {
			w.Header().Set("HX-Retarget", "#ignore-modal-error")
			w.Header().Set("HX-Reswap", "innerHTML")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<div class="notice notice-err">Failed marking as Not Duplicates: %s</div>`, template.HTMLEscapeString(err.Error()))
			return
		}
		s.writeDuplicatesListResponse(w, r.Context(), tier, q, page, true, "Failed marking as Not Duplicates: "+err.Error(), false)
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})

	msg := fmt.Sprintf("Marked %d pair(s) as Not Duplicates (excluded from future scans)", added)
	if label := store.IgnoredReasonCategoryLabel(reasonCategory); label != "" {
		msg = fmt.Sprintf("Marked %d pair(s) as Not Duplicates - %s", added, label)
	}
	s.writeDuplicatesListResponse(w, r.Context(), tier, q, page, false, msg, fromModal)
}

func (s *Server) handleUnignoreDuplicateUI(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	bookIDA := strings.TrimSpace(r.FormValue("book_id_a"))
	bookIDB := strings.TrimSpace(r.FormValue("book_id_b"))
	q := strings.TrimSpace(r.FormValue("q"))
	page, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("page")))

	if err := s.pipeline.UnignoreDuplicatePair(r.Context(), bookIDA, bookIDB); err != nil {
		s.writeDuplicatesListResponse(w, r.Context(), "ignored", q, page, true, "Failed to un-ignore pair: "+err.Error(), false)
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	s.writeDuplicatesListResponse(w, r.Context(), "ignored", q, page, false, "Removed pair from Ignored list - click Run Scan to re-detect", false)
}
