package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

const uploadIdleDeadline = 5 * time.Minute

type uploadedFileAPIItem struct {
	OriginalName     string `json:"original_name"`
	FinalName        string `json:"final_name"`
	RelativePath     string `json:"relative_path"`
	SizeBytes        int64  `json:"size_bytes"`
	CollisionRenamed bool   `json:"collision_renamed"`
	ForgeID          string `json:"forge_id,omitempty"`
}

type trackRowVM struct {
	RelPath         string
	NaturalIndex    int
	TrackNumber     int
	ChapterTitle    string
	DetectedTitle   string
	FilenameTitle   string
	DurationDisplay string
	HasOverride     bool
}

type tracksModalVM struct {
	Book            store.Book
	ShortID         string
	DisplayTitle    string
	FolderName      string
	TrackCount      int
	DurationDisplay string
	HasOverrides    bool
	Tracks          []trackRowVM
}

// handleIncomingUploadAPI streams single-file audiobook uploads directly to a hidden
// .upload-<uuid>.part file inside incoming_dir via r.MultipartReader(), atomically
// places each file with collision auto-suffixing, and triggers incoming_sync.
func (s *Server) handleIncomingUploadAPI(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	extendReadDeadline := func() {
		// Ignore http.ErrNotSupported (e.g. httptest.ResponseRecorder).
		_ = rc.SetReadDeadline(time.Now().Add(uploadIdleDeadline))
	}
	extendReadDeadline()
	_ = rc.SetWriteDeadline(time.Time{})

	mr, err := r.MultipartReader()
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "expected multipart/form-data upload: "+err.Error())
		return
	}

	var uploaded []pipeline.UploadedFileResult
	for {
		extendReadDeadline()
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "failed reading multipart upload: "+err.Error())
			return
		}

		rawName := part.FileName()
		if rawName == "" {
			_ = part.Close()
			continue
		}

		res, saveErr := s.pipeline.SaveIncomingUpload(r.Context(), rawName, part, extendReadDeadline)
		_ = part.Close()
		if saveErr != nil {
			switch {
			case errors.Is(saveErr, pipeline.ErrUnsupportedUploadExt),
				errors.Is(saveErr, pipeline.ErrInvalidUploadFilename),
				errors.Is(saveErr, pipeline.ErrEmptyUpload):
				writeAPIError(w, http.StatusBadRequest, saveErr.Error())
			case errors.Is(saveErr, r.Context().Err()):
				writeAPIError(w, http.StatusRequestTimeout, "upload cancelled or timed out")
			default:
				s.logger.Error("incoming upload failed", "filename", rawName, "err", saveErr)
				writeAPIError(w, http.StatusInternalServerError, "failed saving upload: "+saveErr.Error())
			}
			return
		}
		uploaded = append(uploaded, res)
	}

	if len(uploaded) == 0 {
		writeAPIError(w, http.StatusBadRequest, "no audio file included in upload")
		return
	}

	_ = rc.SetWriteDeadline(time.Now().Add(uploadIdleDeadline))

	// Trigger incoming_sync synchronously so newly uploaded files are indexed in SQLite
	// before the response resolves and the HTMX table refreshes.
	scanSummary, scanErr := s.pipeline.ScanIncoming(r.Context(), nil)
	if scanErr != nil {
		s.logger.Warn("synchronous incoming_sync after upload failed, enqueueing background scan", "err", scanErr)
		_, _ = s.enqueueScan(r.Context())
	} else {
		s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	}

	items := make([]uploadedFileAPIItem, 0, len(uploaded))
	for _, u := range uploaded {
		item := uploadedFileAPIItem{
			OriginalName:     u.OriginalName,
			FinalName:        u.FinalName,
			RelativePath:     u.RelativePath,
			SizeBytes:        u.SizeBytes,
			CollisionRenamed: u.CollisionRenamed,
		}
		if b, err := s.store.GetBookByRelativePath(r.Context(), u.RelativePath); err == nil {
			item.ForgeID = b.ForgeID
		}
		items = append(items, item)
	}

	resp := map[string]any{
		"uploaded": items,
		"file":     items[0],
		"scan":     scanSummary,
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleGetIncomingTracksAPI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	book, _, tracks, hasOverrides, err := s.pipeline.ReconcileIncomingFolderTracks(r.Context(), forgeID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound), errors.Is(err, os.ErrNotExist):
			writeAPIError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, pipeline.ErrNotIncomingFolder):
			writeAPIError(w, http.StatusBadRequest, err.Error())
		default:
			writeAPIError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"book_id":       book.ForgeID,
		"title":         bookDisplayName(book),
		"has_overrides": hasOverrides,
		"tracks":        tracks,
	})
}

func (s *Server) handleIncomingTracksModalUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	book, bookDir, tracks, hasOverrides, err := s.pipeline.ReconcileIncomingFolderTracks(r.Context(), forgeID)
	if err != nil {
		s.renderNotice(w, true, "Cannot open track editor: "+err.Error())
		return
	}

	var totalDur float64
	rows := make([]trackRowVM, 0, len(tracks))
	for _, tr := range tracks {
		totalDur += tr.DurationSec
		rows = append(rows, trackRowVM{
			RelPath:         tr.RelPath,
			NaturalIndex:    tr.NaturalIndex,
			TrackNumber:     tr.TrackNumber,
			ChapterTitle:    tr.ChapterTitle,
			DetectedTitle:   tr.DetectedTitle,
			FilenameTitle:   tr.FilenameTitle,
			DurationDisplay: formatDuration(tr.DurationSec),
			HasOverride:     tr.HasOverride,
		})
	}
	if totalDur <= 0 {
		totalDur = book.DurationSec
	}

	s.renderTemplate(w, "tracks_modal", tracksModalVM{
		Book:            book,
		ShortID:         shortID(book.ForgeID),
		DisplayTitle:    bookDisplayName(book),
		FolderName:      filepath.Base(bookDir),
		TrackCount:      len(rows),
		DurationDisplay: formatDuration(totalDur),
		HasOverrides:    hasOverrides,
		Tracks:          rows,
	})
}

type saveIncomingTracksRequest struct {
	Reset  bool `json:"reset"`
	Tracks []struct {
		RelPath      string `json:"rel_path"`
		TrackNumber  int    `json:"track_number"`
		ChapterTitle string `json:"chapter_title"`
	} `json:"tracks"`
}

func (s *Server) handleSaveIncomingTracksAPI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	isHTMX := strings.EqualFold(r.Header.Get("HX-Request"), "true")
	contentType := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))

	var (
		reset   bool
		updates []store.IncomingTrackOverride
	)

	if strings.HasPrefix(contentType, "application/json") && !isHTMX {
		var payload saveIncomingTracksRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&payload); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON payload: "+err.Error())
			return
		}
		reset = payload.Reset
		for _, item := range payload.Tracks {
			updates = append(updates, store.IncomingTrackOverride{
				BookID:       forgeID,
				RelPath:      item.RelPath,
				TrackNumber:  item.TrackNumber,
				ChapterTitle: item.ChapterTitle,
			})
		}
	} else {
		if err := r.ParseForm(); err != nil {
			s.writeTracksSaveError(w, isHTMX, http.StatusBadRequest, "Invalid form submission")
			return
		}
		reset = strings.EqualFold(strings.TrimSpace(r.FormValue("reset_overrides")), "true")
		if !reset {
			relPaths := r.Form["rel_path"]
			trackNums := r.Form["track_number"]
			titles := r.Form["chapter_title"]
			if len(relPaths) == 0 {
				s.writeTracksSaveError(w, isHTMX, http.StatusBadRequest, "No tracks submitted")
				return
			}
			for i, rp := range relPaths {
				numRaw := ""
				if i < len(trackNums) {
					numRaw = strings.TrimSpace(trackNums[i])
				}
				num, err := strconv.Atoi(numRaw)
				if err != nil || num < 1 {
					s.writeTracksSaveError(w, isHTMX, http.StatusBadRequest, fmt.Sprintf("Invalid Track # %q for %s (must be a positive integer)", numRaw, rp))
					return
				}
				title := ""
				if i < len(titles) {
					title = titles[i]
				}
				updates = append(updates, store.IncomingTrackOverride{
					BookID:       forgeID,
					RelPath:      rp,
					TrackNumber:  num,
					ChapterTitle: title,
				})
			}
		}
	}

	savedTracks, err := s.pipeline.SaveIncomingFolderTracks(r.Context(), forgeID, updates, reset)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, store.ErrNotFound), errors.Is(err, os.ErrNotExist):
			status = http.StatusNotFound
		case errors.Is(err, store.ErrInvalidInput), errors.Is(err, pipeline.ErrNotIncomingFolder), errors.Is(err, pipeline.ErrInvalidTrackPath):
			status = http.StatusBadRequest
		}
		s.writeTracksSaveError(w, isHTMX, status, err.Error())
		return
	}

	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: forgeID})

	if !isHTMX {
		writeJSON(w, http.StatusOK, map[string]any{
			"book_id": forgeID,
			"reset":   reset,
			"tracks":  savedTracks,
		})
		return
	}

	label := shortID(forgeID)
	if b, getErr := s.store.GetBook(r.Context(), forgeID); getErr == nil {
		label = fmt.Sprintf("%q", bookDisplayName(b))
	}
	msg := fmt.Sprintf("Saved track order & chapter titles for %s (%d tracks)", label, len(savedTracks))
	if reset {
		msg = fmt.Sprintf("Reset track overrides to detected defaults for %s", label)
	}

	// Keep HX-Trigger strictly ASCII.
	trigPayload, _ := json.Marshal(map[string]any{
		"forgeBookSaved": map[string]string{
			"forgeId": forgeID,
			"tab":     "incoming",
		},
	})
	w.Header().Set("HX-Trigger", string(trigPayload))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w,
		`<div id="toast-area" hx-swap-oob="innerHTML"><div class="notice notice-ok">%s</div></div>`,
		template.HTMLEscapeString(msg),
	)
}

func (s *Server) writeTracksSaveError(w http.ResponseWriter, isHTMX bool, status int, msg string) {
	if !isHTMX {
		writeAPIError(w, status, msg)
		return
	}
	w.Header().Set("HX-Retarget", "#tracks-modal-error")
	w.Header().Set("HX-Reswap", "innerHTML")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<div class="notice notice-err">%s</div>`, template.HTMLEscapeString(msg))
}
