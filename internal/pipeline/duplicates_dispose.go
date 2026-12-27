package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

// TransplantDuplicateRequest configures pulling metadata and/or cover art from a
// duplicate loser onto the kept winner, re-pathing the winner to its canonical
// naming.go path, and disposing of the loser.
type TransplantDuplicateRequest struct {
	GroupID                int64  `json:"group_id"`
	WinnerID               string `json:"winner_id"`
	LoserID                string `json:"loser_id"`
	PullMetadata           bool   `json:"pull_metadata"`
	OverwriteExisting      bool   `json:"overwrite_existing"`
	PullCover              bool   `json:"pull_cover"`
	DisposeAction          string `json:"dispose_action"` // "holding" (default) | "delete"
	ConfirmPermanentDelete bool   `json:"confirm_permanent_delete"`
}

// TransplantDuplicateResult summarizes a completed transplant + loser disposition.
type TransplantDuplicateResult struct {
	Winner          store.Book `json:"winner"`
	WinnerMoved     bool       `json:"winner_moved"`
	WinnerBeforeRel string     `json:"winner_before_rel"`
	WinnerAfterRel  string     `json:"winner_after_rel"`
	PulledMetadata  bool       `json:"pulled_metadata"`
	PulledCover     bool       `json:"pulled_cover"`
	HoldingPath     string     `json:"holding_path,omitempty"`
	LoserDeleted    bool       `json:"loser_deleted"`
	OperationID     int64      `json:"operation_id,omitempty"`
}

// MoveDuplicateLoserResult summarizes moving a losing duplicate copy to Holding -> Duplicates.
type MoveDuplicateLoserResult struct {
	Winner      store.Book `json:"winner"`
	Loser       store.Book `json:"loser"`
	HoldingPath string     `json:"holding_path"`
	OperationID int64      `json:"operation_id,omitempty"`
}

// SwapDuplicateGroupRecommended promotes newWinnerID to be the group's recommended
// Keep copy and recomputes member duration deltas relative to newWinnerID.
func (p *Pipeline) SwapDuplicateGroupRecommended(ctx context.Context, groupID int64, newWinnerID string) error {
	newWinnerID = strings.TrimSpace(newWinnerID)
	if groupID <= 0 || newWinnerID == "" {
		return fmt.Errorf("%w: group_id and winner_id are required", store.ErrInvalidInput)
	}
	group, err := p.store.GetDuplicateGroup(ctx, groupID)
	if err != nil {
		return err
	}

	var (
		winner  *store.Book
		runners []store.Book
	)
	for i := range group.Members {
		b := group.Members[i].Book
		if b.ForgeID == newWinnerID {
			copyB := b
			winner = &copyB
		} else {
			runners = append(runners, b)
		}
	}
	if winner == nil {
		return fmt.Errorf("%w: book %q is not a member of duplicate group %d", store.ErrInvalidInput, newWinnerID, groupID)
	}

	deltas := make(map[string]float64, len(group.Members))
	for _, m := range group.Members {
		if m.Book.ForgeID == winner.ForgeID {
			deltas[m.Book.ForgeID] = 0.0
			continue
		}
		d := 0.0
		if winner.DurationSec > 0 && m.Book.DurationSec > 0 {
			d = round2(((m.Book.DurationSec - winner.DurationSec) / winner.DurationSec) * 100.0)
		}
		deltas[m.Book.ForgeID] = d
	}

	reason := "Selected as Keep copy (" + BuildRecommendReason(*winner, runners) + ")"
	return p.store.SetDuplicateGroupRecommendedBook(ctx, groupID, winner.ForgeID, reason, deltas)
}

// MoveDuplicateLoserToHolding moves loserID out of library_dir into the configured
// Holding -> Duplicates directory (paths.duplicates_dir or <incoming_dir>/duplicates,
// never archive_dir) with pre-flight writability checks, collision safety, empty-parent
// pruning strictly below library_dir, SQLite cleanup, group reconciliation, and
// operations_log recording.
func (p *Pipeline) MoveDuplicateLoserToHolding(ctx context.Context, groupID int64, winnerID, loserID string) (MoveDuplicateLoserResult, error) {
	p.normalizeMu.Lock()
	defer p.normalizeMu.Unlock()

	winnerID = strings.TrimSpace(winnerID)
	loserID = strings.TrimSpace(loserID)
	if winnerID == "" || loserID == "" || winnerID == loserID {
		return MoveDuplicateLoserResult{}, fmt.Errorf("%w: distinct winner_id and loser_id are required", store.ErrInvalidInput)
	}
	if !p.cfg.CanShelve() {
		return MoveDuplicateLoserResult{}, errors.New("paths.library_dir is not configured")
	}

	absLib, err := filepath.Abs(p.cfg.Paths.LibraryDir)
	if err != nil {
		return MoveDuplicateLoserResult{}, fmt.Errorf("resolving library_dir: %w", err)
	}
	absLib = filepath.Clean(absLib)

	dupRoot, ok := p.HoldingBucketDir(HoldingBucketDuplicates)
	if !ok || dupRoot == "" {
		return MoveDuplicateLoserResult{}, errors.New("Holding Duplicates directory (paths.duplicates_dir or paths.incoming_dir) is not configured")
	}
	absDupRoot, err := filepath.Abs(dupRoot)
	if err != nil {
		return MoveDuplicateLoserResult{}, fmt.Errorf("resolving duplicates_dir: %w", err)
	}
	absDupRoot = filepath.Clean(absDupRoot)

	winner, err := p.store.GetBook(ctx, winnerID)
	if err != nil {
		return MoveDuplicateLoserResult{}, fmt.Errorf("loading winner book: %w", err)
	}
	loser, err := p.store.GetBook(ctx, loserID)
	if err != nil {
		return MoveDuplicateLoserResult{}, fmt.Errorf("loading loser book: %w", err)
	}
	if winner.Disposition != store.DispositionShelved || loser.Disposition != store.DispositionShelved {
		return MoveDuplicateLoserResult{}, fmt.Errorf("%w: both winner and loser must be shelved library books", store.ErrInvalidInput)
	}

	loserTarget, err := p.InspectBookDiskTarget(loser)
	if err != nil {
		return MoveDuplicateLoserResult{}, err
	}
	if !loserTarget.Exists {
		return MoveDuplicateLoserResult{}, fmt.Errorf("loser book file missing on disk (%s)", loser.RelativePath)
	}
	if !isStrictlyWithinDir(loserTarget.Path, absLib) {
		return MoveDuplicateLoserResult{}, fmt.Errorf("%w: %q is outside library_dir", ErrPathOutsideRoots, loserTarget.Path)
	}

	moveSubject, srcDir, isMultiFile := resolveLibraryMoveSubject(loserTarget)

	// Pre-flight writability checks on BOTH source and Holding -> Duplicates destination BEFORE any mutation.
	if err := verifySourceMovable(moveSubject); err != nil {
		return MoveDuplicateLoserResult{}, err
	}
	if err := ensureHoldingDirWritable(absDupRoot); err != nil {
		return MoveDuplicateLoserResult{}, err
	}

	desired := filepath.Join(absDupRoot, filepath.Base(moveSubject))
	destPath, err := CollisionSafePath(desired, nil)
	if err != nil {
		return MoveDuplicateLoserResult{}, fmt.Errorf("computing collision-safe holding path: %w", err)
	}

	if isMultiFile {
		if err := moveLibraryFolderSafely(moveSubject, destPath); err != nil {
			return MoveDuplicateLoserResult{}, fmt.Errorf("moving duplicate folder to Holding -> Duplicates: %w", err)
		}
		removeEmptyParents(filepath.Dir(srcDir), absLib)
	} else {
		if err := AtomicMove(moveSubject, destPath); err != nil {
			return MoveDuplicateLoserResult{}, fmt.Errorf("moving duplicate file to Holding -> Duplicates: %w", err)
		}
		if !dirHasAudioFiles(srcDir) {
			_ = os.Remove(identity.SidecarPath(srcDir))
		}
		removeEmptyParents(srcDir, absLib)
	}

	// Link moved file to kept winner in duplicate_conflicts so Holding -> Duplicates matches winner immediately.
	winnerPath := winner.RelativePath
	if liveW, ok := p.resolveBookPathFromModel(winner); ok {
		winnerPath = liveW
	}
	_, _ = p.store.CreateDuplicateConflict(ctx, store.DuplicateConflict{
		ForgeID: winner.ForgeID,
		PathA:   winnerPath,
		PathB:   destPath,
	})

	// Capture affected open groups before deleting loser (cascade removes loser from duplicate_group_members).
	affectedGroups := p.collectAffectedGroups(ctx, groupID, loser.ForgeID)

	_ = p.store.ClearDuplicateLinks(ctx, loser.ForgeID)
	if err := p.store.DeleteBook(ctx, loser.ForgeID); err != nil {
		return MoveDuplicateLoserResult{}, fmt.Errorf("removing disposed book from SQLite: %w", err)
	}

	for _, gid := range affectedGroups {
		_ = p.reconcileDuplicateGroup(ctx, gid, store.DupGroupResolved)
	}

	loserCopy := loser
	op, err := p.store.RecordOperation(ctx, store.Operation{
		ForgeID:   winner.ForgeID,
		Operation: store.OperationDuplicateResolve,
		Source:    store.SourceManual,
		BeforeJSON: mustJSON(DuplicateResolveSnapshot{
			Action:        "move_to_holding",
			GroupID:       groupID,
			WinnerID:      winner.ForgeID,
			WinnerPath:    winnerPath,
			WinnerRelPath: winner.RelativePath,
			LoserID:       loser.ForgeID,
			LoserBook:     &loserCopy,
			LoserPath:     moveSubject,
		}),
		AfterJSON: mustJSON(DuplicateResolveSnapshot{
			Action:        "move_to_holding",
			GroupID:       groupID,
			WinnerID:      winner.ForgeID,
			WinnerPath:    winnerPath,
			WinnerRelPath: winner.RelativePath,
			LoserID:       loser.ForgeID,
			HoldingBucket: string(HoldingBucketDuplicates),
			HoldingPath:   destPath,
		}),
	})
	if err != nil && p.logger != nil {
		p.logger.Warn("failed recording duplicate_resolve operation", "winner_id", winner.ForgeID, "err", err)
	}

	return MoveDuplicateLoserResult{
		Winner:      winner,
		Loser:       loser,
		HoldingPath: destPath,
		OperationID: op.ID,
	}, nil
}

// DeleteDuplicateLoser permanently deletes loserID using DeleteBookPermanently
// (after pre-flight writability verification), reconciles its duplicate group(s),
// and records a non-revertible duplicate_resolve audit entry on winnerID.
func (p *Pipeline) DeleteDuplicateLoser(ctx context.Context, groupID int64, winnerID, loserID string) (DeleteBookResult, error) {
	p.normalizeMu.Lock()
	defer p.normalizeMu.Unlock()

	winnerID = strings.TrimSpace(winnerID)
	loserID = strings.TrimSpace(loserID)
	if loserID == "" {
		return DeleteBookResult{}, fmt.Errorf("%w: loser_id is required", store.ErrInvalidInput)
	}
	if winnerID != "" && winnerID == loserID {
		return DeleteBookResult{}, fmt.Errorf("%w: winner_id and loser_id must differ", store.ErrInvalidInput)
	}

	loser, err := p.store.GetBook(ctx, loserID)
	if err != nil {
		return DeleteBookResult{}, err
	}

	// Resolve winner for operations audit trail if caller omitted winnerID.
	var winner *store.Book
	if winnerID != "" {
		if w, wErr := p.store.GetBook(ctx, winnerID); wErr == nil {
			winner = &w
		}
	} else if groupID > 0 {
		if g, gErr := p.store.GetDuplicateGroup(ctx, groupID); gErr == nil {
			for _, m := range g.Members {
				if m.Book.ForgeID != loserID {
					b := m.Book
					winner = &b
					break
				}
			}
		}
	}

	// Pre-flight writability check when file exists on disk.
	loserTarget, err := p.InspectBookDiskTarget(loser)
	if err != nil {
		return DeleteBookResult{}, err
	}
	if loserTarget.Exists {
		moveSubject, _, _ := resolveLibraryMoveSubject(loserTarget)
		if err := verifySourceMovable(moveSubject); err != nil {
			return DeleteBookResult{}, err
		}
	}

	affectedGroups := p.collectAffectedGroups(ctx, groupID, loser.ForgeID)

	res, err := p.DeleteBookPermanently(ctx, loserID)
	if err != nil {
		return DeleteBookResult{}, err
	}

	for _, gid := range affectedGroups {
		_ = p.reconcileDuplicateGroup(ctx, gid, store.DupGroupResolved)
	}

	if winner != nil {
		loserCopy := loser
		winnerPath := winner.RelativePath
		if liveW, ok := p.resolveBookPathFromModel(*winner); ok {
			winnerPath = liveW
		}
		_, _ = p.store.RecordOperation(ctx, store.Operation{
			ForgeID:   winner.ForgeID,
			Operation: store.OperationDuplicateResolve,
			Source:    store.SourceManual,
			BeforeJSON: mustJSON(DuplicateResolveSnapshot{
				Action:        "delete",
				GroupID:       groupID,
				WinnerID:      winner.ForgeID,
				WinnerPath:    winnerPath,
				WinnerRelPath: winner.RelativePath,
				LoserID:       loser.ForgeID,
				LoserBook:     &loserCopy,
				LoserPath:     res.DeletedPath,
			}),
			AfterJSON: mustJSON(DuplicateResolveSnapshot{
				Action:        "delete",
				GroupID:       groupID,
				WinnerID:      winner.ForgeID,
				WinnerPath:    winnerPath,
				WinnerRelPath: winner.RelativePath,
				LoserID:       loser.ForgeID,
				Deleted:       true,
			}),
		})
	}

	return res, nil
}

// TransplantDuplicateAndDispose pulls metadata and/or cover art from loser onto
// winner's audio, rewrites winner's embedded tags/cover, disposes of loser
// (default: Holding -> Duplicates, or permanent delete when confirmed), moves
// winner to its canonical naming.go path (pruning empty parents below library_dir),
// updates SQLite, reconciles duplicate groups, and logs before/after operations.
func (p *Pipeline) TransplantDuplicateAndDispose(ctx context.Context, req TransplantDuplicateRequest) (TransplantDuplicateResult, error) {
	p.normalizeMu.Lock()
	defer p.normalizeMu.Unlock()

	winnerID := strings.TrimSpace(req.WinnerID)
	loserID := strings.TrimSpace(req.LoserID)
	if winnerID == "" || loserID == "" || winnerID == loserID {
		return TransplantDuplicateResult{}, fmt.Errorf("%w: distinct winner_id and loser_id are required", store.ErrInvalidInput)
	}
	if !req.PullMetadata && !req.PullCover {
		return TransplantDuplicateResult{}, fmt.Errorf("%w: select metadata and/or cover art to pull", store.ErrInvalidInput)
	}
	dispose := strings.ToLower(strings.TrimSpace(req.DisposeAction))
	if dispose == "" {
		dispose = "holding"
	}
	if dispose != "holding" && dispose != "delete" {
		return TransplantDuplicateResult{}, fmt.Errorf("%w: invalid dispose_action %q (expected holding or delete)", store.ErrInvalidInput, req.DisposeAction)
	}
	if dispose == "delete" && !req.ConfirmPermanentDelete {
		return TransplantDuplicateResult{}, fmt.Errorf("%w: explicit confirmation is required to permanently delete the other copy", store.ErrInvalidInput)
	}
	if !p.cfg.CanShelve() {
		return TransplantDuplicateResult{}, errors.New("paths.library_dir is not configured")
	}

	absLib, err := filepath.Abs(p.cfg.Paths.LibraryDir)
	if err != nil {
		return TransplantDuplicateResult{}, fmt.Errorf("resolving library_dir: %w", err)
	}
	absLib = filepath.Clean(absLib)

	var absDupRoot string
	if dispose == "holding" {
		dupRoot, ok := p.HoldingBucketDir(HoldingBucketDuplicates)
		if !ok || dupRoot == "" {
			return TransplantDuplicateResult{}, errors.New("Holding Duplicates directory (paths.duplicates_dir or paths.incoming_dir) is not configured")
		}
		absDupRoot, err = filepath.Abs(dupRoot)
		if err != nil {
			return TransplantDuplicateResult{}, fmt.Errorf("resolving duplicates_dir: %w", err)
		}
		absDupRoot = filepath.Clean(absDupRoot)
	}

	winner, err := p.store.GetBook(ctx, winnerID)
	if err != nil {
		return TransplantDuplicateResult{}, fmt.Errorf("loading winner book: %w", err)
	}
	loser, err := p.store.GetBook(ctx, loserID)
	if err != nil {
		return TransplantDuplicateResult{}, fmt.Errorf("loading loser book: %w", err)
	}
	if winner.Disposition != store.DispositionShelved || loser.Disposition != store.DispositionShelved {
		return TransplantDuplicateResult{}, fmt.Errorf("%w: both books must be shelved library books", store.ErrInvalidInput)
	}

	winnerTarget, err := p.InspectBookDiskTarget(winner)
	if err != nil {
		return TransplantDuplicateResult{}, err
	}
	if !winnerTarget.Exists || !isStrictlyWithinDir(winnerTarget.Path, absLib) {
		return TransplantDuplicateResult{}, fmt.Errorf("winner book file unavailable inside library_dir (%s)", winner.RelativePath)
	}
	loserTarget, err := p.InspectBookDiskTarget(loser)
	if err != nil {
		return TransplantDuplicateResult{}, err
	}
	if !loserTarget.Exists || !isStrictlyWithinDir(loserTarget.Path, absLib) {
		return TransplantDuplicateResult{}, fmt.Errorf("loser book file unavailable inside library_dir (%s)", loser.RelativePath)
	}

	wMoveSubject, wSrcDir, wIsMulti := resolveLibraryMoveSubject(winnerTarget)
	lMoveSubject, lSrcDir, lIsMulti := resolveLibraryMoveSubject(loserTarget)

	wPrimaryFile := winnerTarget.Path
	var wAudioFiles []string
	if wIsMulti {
		wAudioFiles = audioFilesInDir(wSrcDir)
		if len(wAudioFiles) == 0 {
			return TransplantDuplicateResult{}, fmt.Errorf("winner folder %q contains no audio files", wSrcDir)
		}
		wPrimaryFile = wAudioFiles[0]
	} else {
		wAudioFiles = []string{wPrimaryFile}
	}

	lPrimaryFile := loserTarget.Path
	if lIsMulti {
		if lf := audioFilesInDir(lSrcDir); len(lf) > 0 {
			lPrimaryFile = lf[0]
		}
	}

	// Build merged winner metadata.
	nextWinner := winner
	if req.PullMetadata {
		mergeBookMetadataForTransplant(&nextWinner, loser, req.OverwriteExisting)
	}
	nextMeta := overlayBookMetadata(media.Metadata{}, nextWinner)
	if !HasValidCoreMetadata(nextMeta.EffectiveAuthor(), nextMeta.EffectiveTitle()) {
		return TransplantDuplicateResult{}, fmt.Errorf("%w: author=%q title=%q", ErrMissingCoreMetadata, nextMeta.EffectiveAuthor(), nextMeta.EffectiveTitle())
	}

	// Compute winner's canonical path via naming.go.
	ext := strings.ToLower(filepath.Ext(wPrimaryFile))
	if ext == "" {
		ext = ".m4b"
	}
	renderedPath, err := RenderShelfPathWithSuffix(
		absLib,
		p.cfg.Naming.ShelfTemplate,
		p.cfg.Naming.FilenameTemplate,
		nextMeta,
		nextWinner.ShelfSuffix,
		ext,
	)
	if err != nil {
		return TransplantDuplicateResult{}, fmt.Errorf("rendering canonical winner path: %w", err)
	}
	destFile := renderedPath
	destDir := filepath.Dir(destFile)
	if wIsMulti {
		destFile = filepath.Join(destDir, filepath.Base(wPrimaryFile))
	}
	winnerNeedsMove := filepath.Clean(wPrimaryFile) != filepath.Clean(destFile)
	if wIsMulti {
		winnerNeedsMove = filepath.Clean(wSrcDir) != filepath.Clean(destDir)
	}

	// Pre-flight writability & collision checks across winner, loser, and destinations BEFORE any mutation.
	if err := verifySourceMovable(wMoveSubject); err != nil {
		return TransplantDuplicateResult{}, fmt.Errorf("winner pre-flight failed: %w", err)
	}
	if err := verifySourceMovable(lMoveSubject); err != nil {
		return TransplantDuplicateResult{}, fmt.Errorf("loser pre-flight failed: %w", err)
	}
	if dispose == "holding" {
		if err := ensureHoldingDirWritable(absDupRoot); err != nil {
			return TransplantDuplicateResult{}, err
		}
	}
	if winnerNeedsMove {
		ancestor, err := deepestExistingDirWithinRoot(destDir, absLib)
		if err != nil {
			return TransplantDuplicateResult{}, err
		}
		if err := probeDirWritable(ancestor); err != nil {
			return TransplantDuplicateResult{}, err
		}
		if err := checkTransplantDestinationAvailable(absLib, wPrimaryFile, wSrcDir, lPrimaryFile, lSrcDir, destFile, destDir, wIsMulti); err != nil {
			return TransplantDuplicateResult{}, err
		}
	}

	// Extract loser's cover into memory BEFORE moving/deleting loser.
	var (
		coverBytes  []byte
		pulledCover bool
	)
	if req.PullCover {
		if data, _, cErr := media.ExtractCoverOrFolder(ctx, lPrimaryFile); cErr == nil && len(data) > 0 {
			coverBytes = data
		} else if !req.PullMetadata {
			return TransplantDuplicateResult{}, errors.New("other copy has no embedded or folder cover art to pull")
		}
	}

	// Step 1: Rewrite winner's embedded tags (and cover art if requested).
	var (
		beforeWinnerTags media.Metadata
		afterWinnerTags  media.Metadata
	)
	if existingTags, rErr := media.ReadTags(ctx, wPrimaryFile); rErr == nil {
		beforeWinnerTags = existingTags
		afterWinnerTags = existingTags
	} else {
		beforeWinnerTags = overlayBookMetadata(media.Metadata{}, winner)
		afterWinnerTags = beforeWinnerTags
	}

	if req.PullMetadata {
		patch := fullTagPatchFromBook(nextWinner)
		for idx, af := range wAudioFiles {
			bef, aft, wErr := media.WriteTags(ctx, af, patch, p.cfg.Safety.SafeTagWrites)
			if wErr != nil {
				return TransplantDuplicateResult{}, fmt.Errorf("writing transplanted tags onto winner: %w", wErr)
			}
			if idx == 0 {
				beforeWinnerTags = bef
				afterWinnerTags = aft
			}
		}
	}

	if len(coverBytes) > 0 {
		for _, af := range wAudioFiles {
			if embErr := media.EmbedCover(ctx, af, coverBytes, p.cfg.Safety.SafeTagWrites); embErr != nil {
				if req.PullMetadata {
					_, _, _ = media.WriteTags(ctx, wPrimaryFile, media.PatchFromMetadata(beforeWinnerTags), p.cfg.Safety.SafeTagWrites)
				}
				return TransplantDuplicateResult{}, fmt.Errorf("embedding transplanted cover onto winner: %w", embErr)
			}
		}
		pulledCover = true
		hc := true
		nextWinner.HasCover = &hc
	}

	// Step 2: Dispose of loser BEFORE moving winner (so if winner's canonical folder was occupied by loser,
	// it is now completely free!).
	var (
		holdingPath  string
		loserDeleted bool
	)
	affectedGroups := p.collectAffectedGroups(ctx, req.GroupID, loser.ForgeID)

	if dispose == "holding" {
		desired := filepath.Join(absDupRoot, filepath.Base(lMoveSubject))
		destHolding, colErr := CollisionSafePath(desired, nil)
		if colErr != nil {
			if req.PullMetadata {
				_, _, _ = media.WriteTags(ctx, wPrimaryFile, media.PatchFromMetadata(beforeWinnerTags), p.cfg.Safety.SafeTagWrites)
			}
			return TransplantDuplicateResult{}, colErr
		}
		var mvErr error
		if lIsMulti {
			mvErr = moveLibraryFolderSafely(lMoveSubject, destHolding)
			if mvErr == nil {
				removeEmptyParents(filepath.Dir(lSrcDir), absLib)
			}
		} else {
			mvErr = AtomicMove(lMoveSubject, destHolding)
			if mvErr == nil {
				if !dirHasAudioFiles(lSrcDir) {
					_ = os.Remove(identity.SidecarPath(lSrcDir))
				}
				removeEmptyParents(lSrcDir, absLib)
			}
		}
		if mvErr != nil {
			if req.PullMetadata {
				_, _, _ = media.WriteTags(ctx, wPrimaryFile, media.PatchFromMetadata(beforeWinnerTags), p.cfg.Safety.SafeTagWrites)
			}
			return TransplantDuplicateResult{}, fmt.Errorf("moving loser to Holding -> Duplicates: %w", mvErr)
		}
		holdingPath = destHolding
		_ = p.store.ClearDuplicateLinks(ctx, loser.ForgeID)
		_ = p.store.DeleteBook(ctx, loser.ForgeID)
	} else {
		if _, delErr := p.DeleteBookPermanently(ctx, loser.ForgeID); delErr != nil {
			if req.PullMetadata {
				_, _, _ = media.WriteTags(ctx, wPrimaryFile, media.PatchFromMetadata(beforeWinnerTags), p.cfg.Safety.SafeTagWrites)
			}
			return TransplantDuplicateResult{}, fmt.Errorf("deleting loser book: %w", delErr)
		}
		loserDeleted = true
	}

	// Step 3: Move winner to canonical naming.go path if changed and prune empty old parents.
	finalWinnerFile := wPrimaryFile
	finalWinnerDir := wSrcDir
	winnerMoved := false
	if winnerNeedsMove {
		var mvErr error
		if wIsMulti {
			mvErr = moveLibraryFolderSafely(wSrcDir, destDir)
		} else {
			mvErr = moveLibraryFileSafely(wPrimaryFile, destFile)
		}
		if mvErr != nil {
			// Winner tags/cover are already written and loser is already disposed; keep SQLite synced with winner's current disk path.
			if st, stErr := os.Stat(wPrimaryFile); stErr == nil {
				nextWinner.FileSize = st.Size()
				nextWinner.FileMtime = st.ModTime().Unix()
			}
			nextWinner.TagStamped = true
			_, _ = p.store.UpdateBook(ctx, nextWinner)
			for _, gid := range affectedGroups {
				_ = p.reconcileDuplicateGroup(ctx, gid, store.DupGroupResolved)
			}
			return TransplantDuplicateResult{}, fmt.Errorf("transplanted metadata and disposed loser, but moving winner to %q failed: %w", destFile, mvErr)
		}
		finalWinnerFile = destFile
		finalWinnerDir = destDir
		winnerMoved = true

		if !wIsMulti {
			if filepath.Clean(wSrcDir) != filepath.Clean(destDir) {
				if !dirHasAudioFiles(wSrcDir) {
					_ = os.Remove(identity.SidecarPath(wSrcDir))
				}
				removeEmptyParents(wSrcDir, absLib)
			}
		} else {
			removeEmptyParents(filepath.Dir(wSrcDir), absLib)
		}
		_ = identity.WriteSidecar(finalWinnerDir, winner.ForgeID)
	} else {
		_ = identity.WriteSidecar(finalWinnerDir, winner.ForgeID)
	}

	// Update Holding -> Duplicates conflict link to point at winner's final path.
	if holdingPath != "" {
		_, _ = p.store.CreateDuplicateConflict(ctx, store.DuplicateConflict{
			ForgeID: winner.ForgeID,
			PathA:   finalWinnerFile,
			PathB:   holdingPath,
		})
	}

	// Step 4: Update winner SQLite row and reconcile duplicate group(s).
	relFinal := p.relativePath(finalWinnerFile)
	if rel, rErr := filepath.Rel(absLib, finalWinnerFile); rErr == nil {
		relFinal = filepath.ToSlash(rel)
	}
	nextWinner.RelativePath = relFinal
	nextWinner.TagStamped = true
	if st, stErr := os.Stat(finalWinnerFile); stErr == nil {
		nextWinner.FileSize = st.Size()
		nextWinner.FileMtime = st.ModTime().Unix()
	}
	updatedWinner, err := p.store.UpdateBook(ctx, nextWinner)
	if err != nil {
		return TransplantDuplicateResult{}, fmt.Errorf("updating winner in SQLite after transplant: %w", err)
	}

	for _, gid := range affectedGroups {
		_ = p.reconcileDuplicateGroup(ctx, gid, store.DupGroupResolved)
	}

	// Step 5: Record before/after duplicate_resolve operation on winner.
	loserCopy := loser
	op, _ := p.store.RecordOperation(ctx, store.Operation{
		ForgeID:   winner.ForgeID,
		Operation: store.OperationDuplicateResolve,
		Source:    store.SourceManual,
		BeforeJSON: mustJSON(DuplicateResolveSnapshot{
			Action:        "transplant",
			GroupID:       req.GroupID,
			WinnerID:      winner.ForgeID,
			WinnerPath:    wPrimaryFile,
			WinnerRelPath: winner.RelativePath,
			WinnerTags:    beforeWinnerTags,
			LoserID:       loser.ForgeID,
			LoserBook:     &loserCopy,
			LoserPath:     lMoveSubject,
		}),
		AfterJSON: mustJSON(DuplicateResolveSnapshot{
			Action:         "transplant",
			GroupID:        req.GroupID,
			WinnerID:       winner.ForgeID,
			WinnerPath:     finalWinnerFile,
			WinnerRelPath:  relFinal,
			WinnerTags:     afterWinnerTags,
			LoserID:        loser.ForgeID,
			HoldingBucket:  string(HoldingBucketDuplicates),
			HoldingPath:    holdingPath,
			Deleted:        loserDeleted,
			PulledMetadata: req.PullMetadata,
			PulledCover:    pulledCover,
		}),
	})

	return TransplantDuplicateResult{
		Winner:          updatedWinner,
		WinnerMoved:     winnerMoved,
		WinnerBeforeRel: winner.RelativePath,
		WinnerAfterRel:  relFinal,
		PulledMetadata:  req.PullMetadata,
		PulledCover:     pulledCover,
		HoldingPath:     holdingPath,
		LoserDeleted:    loserDeleted,
		OperationID:     op.ID,
	}, nil
}

// IgnoreDuplicateGroup marks every pair of members in groupID as not duplicates
// in duplicate_ignored_pairs and dismisses the group immediately.
func (p *Pipeline) IgnoreDuplicateGroup(ctx context.Context, groupID int64) (int, error) {
	return p.IgnoreDuplicateGroupWithRationale(ctx, groupID, "", "")
}

// IgnoreDuplicateGroupWithRationale marks every pair of members in groupID as not
// duplicates, recording optional rationale (reason_category, reason_note) and an
// immutable scanner context_json snapshot per pair, then dismisses the group.
func (p *Pipeline) IgnoreDuplicateGroupWithRationale(ctx context.Context, groupID int64, reasonCategory, reasonNote string) (int, error) {
	group, err := p.store.GetDuplicateGroup(ctx, groupID)
	if err != nil {
		return 0, err
	}
	added := 0
	for i := 0; i < len(group.Members); i++ {
		for j := i + 1; j < len(group.Members); j++ {
			bA := group.Members[i].Book
			bB := group.Members[j].Book
			ctxJSON := buildIgnoredPairContextJSON(&group, bA, bB)
			if err := p.store.AddIgnoredDuplicatePairWithRationale(ctx, store.IgnoredDuplicatePairInput{
				BookIDA:        bA.ForgeID,
				BookIDB:        bB.ForgeID,
				ReasonCategory: reasonCategory,
				ReasonNote:     reasonNote,
				ContextJSON:    ctxJSON,
			}); err != nil {
				return added, err
			}
			added++
		}
	}
	if err := p.store.UpdateDuplicateGroupAfterDisposition(ctx, groupID, store.DupGroupDismissed, "", "", nil); err != nil {
		return added, err
	}
	return added, nil
}

// IgnoreDuplicateMember ignores memberID against every other member of groupID
// and reconciles groupID (dismissing it if fewer than 2 members remain, or keeping
// the remaining >= 2 members cleanly re-scored).
func (p *Pipeline) IgnoreDuplicateMember(ctx context.Context, groupID int64, memberID string) (int, error) {
	return p.IgnoreDuplicateMemberWithRationale(ctx, groupID, memberID, "", "")
}

// IgnoreDuplicateMemberWithRationale ignores memberID against every other member of
// groupID with optional rationale and immutable context_json snapshot capture.
func (p *Pipeline) IgnoreDuplicateMemberWithRationale(ctx context.Context, groupID int64, memberID, reasonCategory, reasonNote string) (int, error) {
	memberID = strings.TrimSpace(memberID)
	if memberID == "" {
		return 0, fmt.Errorf("%w: member_id is required", store.ErrInvalidInput)
	}
	group, err := p.store.GetDuplicateGroup(ctx, groupID)
	if err != nil {
		return 0, err
	}

	var targetBook *store.Book
	for i := range group.Members {
		if group.Members[i].Book.ForgeID == memberID {
			b := group.Members[i].Book
			targetBook = &b
			break
		}
	}
	if targetBook == nil {
		return 0, fmt.Errorf("%w: book %q is not a member of group %d", store.ErrNotFound, memberID, groupID)
	}

	added := 0
	for _, m := range group.Members {
		if m.Book.ForgeID == memberID {
			continue
		}
		ctxJSON := buildIgnoredPairContextJSON(&group, *targetBook, m.Book)
		if err := p.store.AddIgnoredDuplicatePairWithRationale(ctx, store.IgnoredDuplicatePairInput{
			BookIDA:        memberID,
			BookIDB:        m.Book.ForgeID,
			ReasonCategory: reasonCategory,
			ReasonNote:     reasonNote,
			ContextJSON:    ctxJSON,
		}); err != nil {
			return added, err
		}
		added++
	}
	if err := p.reconcileDuplicateGroup(ctx, groupID, store.DupGroupDismissed); err != nil {
		return added, err
	}
	return added, nil
}

// IgnoreDuplicatePairDirect records one canonical pair (idA < idB) in
// duplicate_ignored_pairs and reconciles groupID (or any open group containing both).
func (p *Pipeline) IgnoreDuplicatePairDirect(ctx context.Context, groupID int64, idA, idB string) error {
	return p.IgnoreDuplicatePairWithRationale(ctx, groupID, idA, idB, "", "")
}

// IgnoreDuplicatePairWithRationale records one canonical pair (idA < idB) with
// optional rationale and immutable scanner context_json snapshot capture.
func (p *Pipeline) IgnoreDuplicatePairWithRationale(ctx context.Context, groupID int64, idA, idB, reasonCategory, reasonNote string) error {
	var grpPtr *store.DuplicateGroup
	if groupID > 0 {
		if g, err := p.store.GetDuplicateGroup(ctx, groupID); err == nil {
			grpPtr = &g
		}
	}

	var ctxJSON string
	bookA, errA := p.store.GetBook(ctx, strings.TrimSpace(idA))
	bookB, errB := p.store.GetBook(ctx, strings.TrimSpace(idB))
	if errA == nil && errB == nil {
		if grpPtr == nil {
			if sharedID := p.findSharedOpenGroup(ctx, bookA.ForgeID, bookB.ForgeID); sharedID > 0 {
				if g, err := p.store.GetDuplicateGroup(ctx, sharedID); err == nil {
					grpPtr = &g
				}
			}
		}
		ctxJSON = buildIgnoredPairContextJSON(grpPtr, bookA, bookB)
	}

	if err := p.store.AddIgnoredDuplicatePairWithRationale(ctx, store.IgnoredDuplicatePairInput{
		BookIDA:        idA,
		BookIDB:        idB,
		ReasonCategory: reasonCategory,
		ReasonNote:     reasonNote,
		ContextJSON:    ctxJSON,
	}); err != nil {
		return err
	}
	if groupID > 0 {
		return p.reconcileDuplicateGroup(ctx, groupID, store.DupGroupDismissed)
	}
	gA, _ := p.store.FindOpenDuplicateGroupIDsForBook(ctx, idA)
	gB, _ := p.store.FindOpenDuplicateGroupIDsForBook(ctx, idB)
	setB := make(map[int64]struct{}, len(gB))
	for _, id := range gB {
		setB[id] = struct{}{}
	}
	for _, id := range gA {
		if _, ok := setB[id]; ok {
			_ = p.reconcileDuplicateGroup(ctx, id, store.DupGroupDismissed)
		}
	}
	return nil
}

func (p *Pipeline) findSharedOpenGroup(ctx context.Context, idA, idB string) int64 {
	gA, _ := p.store.FindOpenDuplicateGroupIDsForBook(ctx, idA)
	gB, _ := p.store.FindOpenDuplicateGroupIDsForBook(ctx, idB)
	setB := make(map[int64]struct{}, len(gB))
	for _, id := range gB {
		setB[id] = struct{}{}
	}
	for _, id := range gA {
		if _, ok := setB[id]; ok {
			return id
		}
	}
	return 0
}

func snapshotBookForIgnoredPair(b store.Book) store.IgnoredPairBookSnapshot {
	return store.IgnoredPairBookSnapshot{
		ForgeID:        b.ForgeID,
		Title:          b.Title,
		Subtitle:       b.Subtitle,
		Author:         b.Author,
		Narrator:       b.Narrator,
		Series:         b.Series,
		SeriesSequence: b.SeriesIndex,
		AudibleASIN:    b.AudibleASIN,
		Format:         b.Format,
		BitrateKbps:    b.BitrateKbps,
		Channels:       b.Channels,
		DurationSec:    b.DurationSec,
		FileSize:       b.FileSize,
		FilePath:       b.RelativePath,
		IsDramatized:   IsDramatizedEdition(b),
	}
}

func buildIgnoredPairContextJSON(group *store.DuplicateGroup, bA, bB store.Book) string {
	// Order canonically (book_a.forge_id < book_b.forge_id) to match book_id_a, book_id_b.
	if bA.ForgeID > bB.ForgeID {
		bA, bB = bB, bA
	}

	var (
		groupID     int64
		tier        store.DuplicateMatchTier
		matchReason string
		confidence  float64
	)
	if group != nil {
		groupID = group.ID
		tier = group.MatchTier
		matchReason = group.MatchReason
		confidence = group.Confidence
	} else {
		idxA := buildDupBookIndex(0, bA)
		idxB := buildDupBookIndex(1, bB)
		switch {
		case idxA.fingerprint != "" && idxA.fingerprint == idxB.fingerprint:
			tier = store.DupTierExactFingerprint
			confidence = 1.0
			matchReason = "Identical Audio Fingerprint"
		case idxA.asinUpper != "" && idxA.asinUpper == idxB.asinUpper:
			tier = store.DupTierExactASIN
			confidence = 0.99
			matchReason = fmt.Sprintf("Matching ASIN %s", idxA.asinUpper)
		case idxA.authorNorm != "" && idxA.authorNorm == idxB.authorNorm && idxA.exactTitle != "" && idxA.exactTitle == idxB.exactTitle:
			tier = store.DupTierExactAuthorTitle
			confidence = 0.96
			matchReason = "Exact Author + Title"
		default:
			tier = store.DupTierFuzzy
			if c, r, ok := matchFuzzyPair(idxA, idxB); ok {
				confidence = round2(c)
				matchReason = r
			}
		}
	}

	deltaPct := 0.0
	if bA.DurationSec > 0 && bB.DurationSec > 0 {
		deltaPct = round2(((bB.DurationSec - bA.DurationSec) / bA.DurationSec) * 100.0)
	}

	snap := store.IgnoredPairContextSnapshot{
		GroupID:          groupID,
		MatchTier:        tier,
		MatchReason:      matchReason,
		Confidence:       confidence,
		DurationDeltaPct: deltaPct,
		DramatizedMix:    HasMixedDramatizedAndStandard([]store.Book{bA, bB}),
		CapturedAt:       time.Now().UTC().Format(time.RFC3339),
		BookA:            snapshotBookForIgnoredPair(bA),
		BookB:            snapshotBookForIgnoredPair(bB),
	}
	return mustJSON(snap)
}

// UnignoreDuplicatePair removes (idA, idB) from duplicate_ignored_pairs so future
// library_duplicate_scan runs can detect the pair again.
func (p *Pipeline) UnignoreDuplicatePair(ctx context.Context, idA, idB string) error {
	return p.store.RemoveIgnoredDuplicatePair(ctx, idA, idB)
}

func (p *Pipeline) collectAffectedGroups(ctx context.Context, primaryGroupID int64, bookID string) []int64 {
	seen := make(map[int64]struct{})
	var ids []int64
	if primaryGroupID > 0 {
		seen[primaryGroupID] = struct{}{}
		ids = append(ids, primaryGroupID)
	}
	if more, err := p.store.FindOpenDuplicateGroupIDsForBook(ctx, bookID); err == nil {
		for _, id := range more {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (p *Pipeline) reconcileDuplicateGroup(ctx context.Context, groupID int64, terminalStatus store.DuplicateGroupStatus) error {
	group, err := p.store.GetDuplicateGroup(ctx, groupID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}

	if len(group.Members) < 2 {
		return p.store.UpdateDuplicateGroupAfterDisposition(ctx, groupID, terminalStatus, "", "", nil)
	}

	ignoredPairs, _ := p.store.ListIgnoredDuplicatePairs(ctx)
	isIgnored := func(a, b string) bool {
		_, ok := ignoredPairs[canonicalPairKey(a, b)]
		return ok
	}

	// Keep the maximal non-ignored subset anchored on the highest-scoring / recommended book
	// so no open group ever contains an ignored pair.
	books := make([]store.Book, 0, len(group.Members))
	for _, m := range group.Members {
		books = append(books, m.Book)
	}
	sort.Slice(books, func(i, j int) bool {
		si, sj := ScoreBookForKeep(books[i]), ScoreBookForKeep(books[j])
		if si != sj {
			return si > sj
		}
		if books[i].FileSize != books[j].FileSize {
			return books[i].FileSize > books[j].FileSize
		}
		return books[i].ForgeID < books[j].ForgeID
	})

	kept := make([]store.Book, 0, len(books))
	for _, cand := range books {
		conflict := false
		for _, existing := range kept {
			if isIgnored(cand.ForgeID, existing.ForgeID) {
				conflict = true
				break
			}
		}
		if !conflict {
			kept = append(kept, cand)
		}
	}

	if len(kept) < 2 {
		return p.store.UpdateDuplicateGroupAfterDisposition(ctx, groupID, terminalStatus, "", "", nil)
	}

	winner := kept[0]
	runners := kept[1:]
	recReason := BuildRecommendReason(winner, runners)

	memberInputs := make([]store.DuplicateGroupMemberInput, 0, len(kept))
	for idx, b := range kept {
		delta := 0.0
		if idx > 0 && winner.DurationSec > 0 && b.DurationSec > 0 {
			delta = round2(((b.DurationSec - winner.DurationSec) / winner.DurationSec) * 100.0)
		}
		memberInputs = append(memberInputs, store.DuplicateGroupMemberInput{
			BookID:           b.ForgeID,
			DurationDeltaPct: delta,
			KeepScore:        ScoreBookForKeep(b),
		})
	}

	return p.store.UpdateDuplicateGroupAfterDisposition(ctx, groupID, store.DupGroupOpen, winner.ForgeID, recReason, memberInputs)
}

func resolveLibraryMoveSubject(target BookDiskTarget) (moveSubject string, srcDir string, isMultiFile bool) {
	if target.IsFolder {
		return target.Path, target.Path, true
	}
	parent := filepath.Dir(target.Path)
	if len(audioFilesInDir(parent)) > 1 {
		return parent, parent, true
	}
	return target.Path, parent, false
}

func ensureHoldingDirWritable(absDir string) error {
	info, err := os.Stat(absDir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%w: %q is not a directory", ErrPermissionPreflight, absDir)
		}
		return probeDirWritable(absDir)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Walk up to nearest existing parent and probe writability before creating absDir.
	curr := filepath.Dir(absDir)
	for {
		if st, stErr := os.Stat(curr); stErr == nil && st.IsDir() {
			if err := probeDirWritable(curr); err != nil {
				return err
			}
			break
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			return fmt.Errorf("%w: cannot locate existing parent for %q", ErrPermissionPreflight, absDir)
		}
		curr = parent
	}
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		return fmt.Errorf("%w: creating %q: %v", ErrPermissionPreflight, absDir, err)
	}
	return probeDirWritable(absDir)
}

func checkTransplantDestinationAvailable(absLib, wSrcFile, wSrcDir, lSrcFile, lSrcDir, destFile, destDir string, wIsMulti bool) error {
	wInfo, _ := os.Stat(wSrcFile)
	wDirInfo, _ := os.Stat(wSrcDir)
	lInfo, _ := os.Stat(lSrcFile)
	lDirInfo, _ := os.Stat(lSrcDir)

	isWinnerOrLoserFile := func(fi os.FileInfo) bool {
		if fi == nil {
			return false
		}
		return (wInfo != nil && os.SameFile(wInfo, fi)) || (lInfo != nil && os.SameFile(lInfo, fi))
	}
	isWinnerOrLoserDir := func(fi os.FileInfo) bool {
		if fi == nil {
			return false
		}
		return (wDirInfo != nil && os.SameFile(wDirInfo, fi)) || (lDirInfo != nil && os.SameFile(lDirInfo, fi))
	}

	if !wIsMulti {
		if dstInfo, err := os.Stat(destFile); err == nil && !isWinnerOrLoserFile(dstInfo) {
			return fmt.Errorf("%w: destination %q already exists", ErrShelfCollision, destFile)
		}
	}

	if filepath.Clean(wSrcDir) == filepath.Clean(destDir) || filepath.Clean(lSrcDir) == filepath.Clean(destDir) {
		return nil
	}

	if occDir, occFiles := findOccupiedBookDir(absLib, destDir); len(occFiles) > 0 {
		occDirInfo, _ := os.Stat(occDir)
		if !isWinnerOrLoserDir(occDirInfo) {
			for _, f := range occFiles {
				fi, fiErr := os.Stat(f)
				if fiErr == nil && isWinnerOrLoserFile(fi) {
					continue
				}
				return &ShelfCollisionError{
					TargetDir:    destDir,
					ExistingPath: f,
				}
			}
		}
	}
	return nil
}

func mergeBookMetadataForTransplant(dst *store.Book, src store.Book, overwrite bool) {
	applyStr := func(target *string, val string) {
		v := strings.TrimSpace(val)
		if v == "" {
			return
		}
		if overwrite || strings.TrimSpace(*target) == "" {
			*target = v
		}
	}
	applyStr(&dst.Author, src.Author)
	applyStr(&dst.Title, src.Title)
	applyStr(&dst.Subtitle, src.Subtitle)
	applyStr(&dst.Series, src.Series)
	applyStr(&dst.SeriesIndex, src.SeriesIndex)
	applyStr(&dst.Narrator, src.Narrator)
	applyStr(&dst.Genre, src.Genre)
	applyStr(&dst.Publisher, src.Publisher)
	applyStr(&dst.Language, src.Language)
	applyStr(&dst.AudibleASIN, src.AudibleASIN)
	applyStr(&dst.Comment, src.Comment)
	if src.Year != nil && *src.Year > 0 {
		if overwrite || dst.Year == nil || *dst.Year <= 0 {
			y := *src.Year
			dst.Year = &y
		}
	}
}

func fullTagPatchFromBook(b store.Book) media.TagPatch {
	strPtr := func(v string) *string { return &v }
	idCopy := b.ForgeID
	yearVal := 0
	if b.Year != nil && *b.Year > 0 {
		yearVal = *b.Year
	}
	return media.TagPatch{
		ForgeID:     &idCopy,
		Author:      strPtr(strings.TrimSpace(b.Author)),
		AlbumArtist: strPtr(strings.TrimSpace(b.Author)),
		Title:       strPtr(strings.TrimSpace(b.Title)),
		Album:       strPtr(strings.TrimSpace(b.Title)),
		Subtitle:    strPtr(strings.TrimSpace(b.Subtitle)),
		Series:      strPtr(strings.TrimSpace(b.Series)),
		SeriesIndex: strPtr(strings.TrimSpace(b.SeriesIndex)),
		Narrator:    strPtr(strings.TrimSpace(b.Narrator)),
		Year:        &yearVal,
		Genre:       strPtr(strings.TrimSpace(b.Genre)),
		Publisher:   strPtr(strings.TrimSpace(b.Publisher)),
		Language:    strPtr(strings.TrimSpace(b.Language)),
		AudibleASIN: strPtr(strings.ToUpper(strings.TrimSpace(b.AudibleASIN))),
		Comment:     strPtr(strings.TrimSpace(b.Comment)),
	}
}
