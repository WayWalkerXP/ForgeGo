package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

var (
	// ErrAlreadyReverted is returned when attempting to revert an operation already marked reverted.
	ErrAlreadyReverted = errors.New("operation already reverted")
	// ErrNotRevertible is returned when an operation type cannot be reverted automatically.
	ErrNotRevertible = errors.New("operation is not revertible")
)

// TagSnapshot captures file path and full tag state for tag_write and ai_apply operations.
type TagSnapshot struct {
	Path string         `json:"path"`
	Tags media.Metadata `json:"tags"`
}

// MoveSnapshot captures path and workflow state for move/shelve operations.
type MoveSnapshot struct {
	Path         string            `json:"path"`
	RelativePath string            `json:"relative_path"`
	Disposition  store.Disposition `json:"disposition"`
}

// ConvertSnapshot captures paths and codec state for convert operations.
type ConvertSnapshot struct {
	SourcePath  string            `json:"source_path,omitempty"`
	OutputPath  string            `json:"output_path,omitempty"`
	ArchivePath string            `json:"archive_path,omitempty"`
	Codec       string            `json:"codec,omitempty"`
	Disposition store.Disposition `json:"disposition,omitempty"`
}

// NormalizeSnapshot captures both file path and embedded tags for a batch normalize mutation.
type NormalizeSnapshot struct {
	Path         string         `json:"path"`
	RelativePath string         `json:"relative_path"`
	Tags         media.Metadata `json:"tags"`
}

// NormalizeFailureSnapshot records an isolated per-book normalization failure in operations_log.
type NormalizeFailureSnapshot struct {
	Path         string `json:"path"`
	RelativePath string `json:"relative_path"`
	Kind         string `json:"kind"`
	Target       string `json:"target"`
	Error        string `json:"error"`
}

// DuplicateResolveSnapshot captures before/after state for Stage 4B library duplicate
// dispositions (move_to_holding, delete, or transplant) logged on the kept winner book.
type DuplicateResolveSnapshot struct {
	Action         string         `json:"action"` // "move_to_holding" | "delete" | "transplant"
	GroupID        int64          `json:"group_id,omitempty"`
	WinnerID       string         `json:"winner_id"`
	WinnerPath     string         `json:"winner_path,omitempty"`
	WinnerRelPath  string         `json:"winner_relative_path,omitempty"`
	WinnerTags     media.Metadata `json:"winner_tags,omitempty"`
	LoserID        string         `json:"loser_id"`
	LoserBook      *store.Book    `json:"loser_book,omitempty"`
	LoserPath      string         `json:"loser_path,omitempty"`
	HoldingBucket  string         `json:"holding_bucket,omitempty"`
	HoldingPath    string         `json:"holding_path,omitempty"`
	Deleted        bool           `json:"deleted,omitempty"`
	PulledMetadata bool           `json:"pulled_metadata,omitempty"`
	PulledCover    bool           `json:"pulled_cover,omitempty"`
}

// RevertOperation reverts a recorded operation from operations_log using its
// before_json and after_json snapshots, stamps reverted_at on the original
// record, and appends a forward revert audit entry.
func (p *Pipeline) RevertOperation(ctx context.Context, opID int64) (store.Operation, error) {
	op, err := p.store.GetOperation(ctx, opID)
	if err != nil {
		return store.Operation{}, err
	}
	if op.RevertedAt != nil {
		return store.Operation{}, fmt.Errorf("%w: operation %d was reverted at %s", ErrAlreadyReverted, op.ID, op.RevertedAt.Format(time.RFC3339))
	}

	var revertBefore, revertAfter string

	switch op.Operation {
	case store.OperationMove:
		revertBefore, revertAfter, err = p.revertMove(ctx, op)
	case store.OperationTagWrite, store.OperationAIApply:
		revertBefore, revertAfter, err = p.revertTagWrite(ctx, op)
	case store.OperationConvert:
		revertBefore, revertAfter, err = p.revertConvert(ctx, op)
	case store.OperationNormalize:
		revertBefore, revertAfter, err = p.revertNormalize(ctx, op)
	case store.OperationDuplicateResolve:
		revertBefore, revertAfter, err = p.revertDuplicateResolve(ctx, op)
	default:
		return store.Operation{}, fmt.Errorf("%w: operation type %q", ErrNotRevertible, op.Operation)
	}
	if err != nil {
		return store.Operation{}, fmt.Errorf("reverting operation %d (%s): %w", op.ID, op.Operation, err)
	}

	now := time.Now().UTC()
	if err := p.store.MarkOperationReverted(ctx, op.ID, now); err != nil {
		return store.Operation{}, fmt.Errorf("marking operation %d reverted: %w", op.ID, err)
	}

	revertOp, err := p.store.RecordOperation(ctx, store.Operation{
		ForgeID:    op.ForgeID,
		Operation:  store.OperationRevert,
		Source:     store.SourceManual,
		BeforeJSON: revertBefore,
		AfterJSON:  revertAfter,
		CreatedAt:  now,
	})
	if err != nil {
		return store.Operation{}, fmt.Errorf("recording revert audit entry for operation %d: %w", op.ID, err)
	}

	return revertOp, nil
}

func (p *Pipeline) revertMove(ctx context.Context, op store.Operation) (string, string, error) {
	var before, after MoveSnapshot
	if err := json.Unmarshal([]byte(op.BeforeJSON), &before); err != nil {
		return "", "", fmt.Errorf("decoding move before_json: %w", err)
	}
	if err := json.Unmarshal([]byte(op.AfterJSON), &after); err != nil {
		return "", "", fmt.Errorf("decoding move after_json: %w", err)
	}
	if before.Path == "" || after.Path == "" {
		return "", "", fmt.Errorf("%w: move snapshot missing path", ErrNotRevertible)
	}

	if err := AtomicMove(after.Path, before.Path); err != nil {
		return "", "", fmt.Errorf("moving %q back to %q: %w", after.Path, before.Path, err)
	}

	if p.cfg.Paths.LibraryDir != "" {
		removeEmptyParents(filepath.Dir(after.Path), p.cfg.Paths.LibraryDir)
	}

	if book, err := p.store.GetBook(ctx, op.ForgeID); err == nil {
		if before.RelativePath != "" {
			book.RelativePath = before.RelativePath
		} else {
			book.RelativePath = before.Path
		}
		if before.Disposition.Valid() {
			book.Disposition = before.Disposition
		}
		if _, err := p.store.UpdateBook(ctx, book); err != nil {
			return "", "", fmt.Errorf("updating book after move revert: %w", err)
		}
	}

	return op.AfterJSON, op.BeforeJSON, nil
}

func (p *Pipeline) revertTagWrite(ctx context.Context, op store.Operation) (string, string, error) {
	var before, after TagSnapshot
	if err := json.Unmarshal([]byte(op.BeforeJSON), &before); err != nil {
		return "", "", fmt.Errorf("decoding tag before_json: %w", err)
	}
	if err := json.Unmarshal([]byte(op.AfterJSON), &after); err != nil {
		return "", "", fmt.Errorf("decoding tag after_json: %w", err)
	}

	targetPath := after.Path
	if targetPath == "" {
		targetPath = before.Path
	}
	// If the book has since been moved, resolve its current live location from SQLite.
	if _, statErr := os.Stat(targetPath); statErr != nil {
		if live, ok := p.resolveLiveBookPath(ctx, op.ForgeID); ok {
			targetPath = live
		}
	}
	if targetPath == "" {
		return "", "", fmt.Errorf("%w: cannot locate audio file to revert tags", ErrNotRevertible)
	}

	patch := media.PatchFromMetadata(before.Tags)
	prevMeta, restoredMeta, err := media.WriteTags(ctx, targetPath, patch, p.cfg.Safety.SafeTagWrites)
	if err != nil {
		return "", "", fmt.Errorf("restoring tags on %q: %w", targetPath, err)
	}

	if book, err := p.store.GetBook(ctx, op.ForgeID); err == nil {
		applyMetadataToBook(&book, restoredMeta)
		if _, err := p.store.UpdateBook(ctx, book); err != nil {
			return "", "", fmt.Errorf("syncing book metadata after tag revert: %w", err)
		}
	}

	beforeBytes := mustJSON(TagSnapshot{Path: targetPath, Tags: prevMeta})
	afterBytes := mustJSON(TagSnapshot{Path: targetPath, Tags: restoredMeta})
	return beforeBytes, afterBytes, nil
}

func (p *Pipeline) revertConvert(ctx context.Context, op store.Operation) (string, string, error) {
	var before, after ConvertSnapshot
	if err := json.Unmarshal([]byte(op.BeforeJSON), &before); err != nil {
		return "", "", fmt.Errorf("decoding convert before_json: %w", err)
	}
	if err := json.Unmarshal([]byte(op.AfterJSON), &after); err != nil {
		return "", "", fmt.Errorf("decoding convert after_json: %w", err)
	}
	if after.ArchivePath == "" || before.SourcePath == "" {
		return "", "", fmt.Errorf("%w: convert snapshot missing archive or source path", ErrNotRevertible)
	}

	if _, err := os.Stat(after.ArchivePath); err != nil {
		return "", "", fmt.Errorf("archived original %q unavailable: %w", after.ArchivePath, err)
	}

	if err := os.MkdirAll(filepath.Dir(before.SourcePath), 0o755); err != nil {
		return "", "", fmt.Errorf("creating restore parent directory: %w", err)
	}
	info, err := os.Stat(after.ArchivePath)
	if err != nil {
		return "", "", err
	}
	if info.IsDir() {
		if err := os.Rename(after.ArchivePath, before.SourcePath); err != nil {
			if err := copyDirVerified(after.ArchivePath, before.SourcePath); err != nil {
				return "", "", fmt.Errorf("restoring archived folder: %w", err)
			}
			_ = os.RemoveAll(after.ArchivePath)
		}
	} else {
		if err := AtomicMove(after.ArchivePath, before.SourcePath); err != nil {
			return "", "", fmt.Errorf("restoring archived original: %w", err)
		}
	}

	if after.OutputPath != "" {
		_ = os.Remove(after.OutputPath)
	}

	if book, err := p.store.GetBook(ctx, op.ForgeID); err == nil {
		book.RelativePath = p.relativePath(before.SourcePath)
		if before.Disposition.Valid() {
			book.Disposition = before.Disposition
		} else {
			book.Disposition = store.DispositionIncoming
		}
		if _, err := p.store.UpdateBook(ctx, book); err != nil {
			return "", "", fmt.Errorf("updating book after convert revert: %w", err)
		}
	}

	return op.AfterJSON, op.BeforeJSON, nil
}

func (p *Pipeline) revertNormalize(ctx context.Context, op store.Operation) (string, string, error) {
	var before, after NormalizeSnapshot
	if err := json.Unmarshal([]byte(op.BeforeJSON), &before); err != nil {
		return "", "", fmt.Errorf("decoding normalize before_json: %w", err)
	}
	if err := json.Unmarshal([]byte(op.AfterJSON), &after); err != nil {
		return "", "", fmt.Errorf("decoding normalize after_json: %w", err)
	}
	if before.Path == "" || after.Path == "" {
		return "", "", fmt.Errorf("%w: normalize snapshot missing path", ErrNotRevertible)
	}

	currentPath := after.Path
	if filepath.Clean(after.Path) != filepath.Clean(before.Path) {
		if err := moveLibraryFileSafely(after.Path, before.Path); err != nil {
			return "", "", fmt.Errorf("moving %q back to %q: %w", after.Path, before.Path, err)
		}
		if p.cfg.Paths.LibraryDir != "" {
			afterDir := filepath.Dir(after.Path)
			beforeDir := filepath.Dir(before.Path)
			if filepath.Clean(afterDir) != filepath.Clean(beforeDir) {
				if !dirHasAudioFiles(afterDir) {
					_ = os.Remove(identity.SidecarPath(afterDir))
				}
				removeEmptyParents(afterDir, p.cfg.Paths.LibraryDir)
			}
			_ = identity.WriteSidecar(beforeDir, op.ForgeID)
		}
		currentPath = before.Path
	}

	patch := media.PatchFromMetadata(before.Tags)
	prevMeta, restoredMeta, err := media.WriteTags(ctx, currentPath, patch, p.cfg.Safety.SafeTagWrites)
	if err != nil {
		return "", "", fmt.Errorf("restoring tags on %q: %w", currentPath, err)
	}

	if book, err := p.store.GetBook(ctx, op.ForgeID); err == nil {
		applyMetadataToBook(&book, restoredMeta)
		if before.RelativePath != "" {
			book.RelativePath = before.RelativePath
		} else {
			book.RelativePath = p.relativePath(currentPath)
		}
		if st, statErr := os.Stat(currentPath); statErr == nil {
			book.FileSize = st.Size()
			book.FileMtime = st.ModTime().Unix()
		}
		if _, err := p.store.UpdateBook(ctx, book); err != nil {
			return "", "", fmt.Errorf("syncing book after normalize revert: %w", err)
		}
	}

	beforeBytes := mustJSON(NormalizeSnapshot{Path: after.Path, RelativePath: after.RelativePath, Tags: prevMeta})
	afterBytes := mustJSON(NormalizeSnapshot{Path: currentPath, RelativePath: before.RelativePath, Tags: restoredMeta})
	return beforeBytes, afterBytes, nil
}

func (p *Pipeline) revertDuplicateResolve(ctx context.Context, op store.Operation) (string, string, error) {
	var before, after DuplicateResolveSnapshot
	if err := json.Unmarshal([]byte(op.BeforeJSON), &before); err != nil {
		return "", "", fmt.Errorf("decoding duplicate_resolve before_json: %w", err)
	}
	if err := json.Unmarshal([]byte(op.AfterJSON), &after); err != nil {
		return "", "", fmt.Errorf("decoding duplicate_resolve after_json: %w", err)
	}
	if after.Deleted {
		return "", "", fmt.Errorf("%w: permanent duplicate deletion cannot be reverted", ErrNotRevertible)
	}

	// 1. If transplant moved or retagged the winner, restore winner first (so if winner moved
	// into loser's old folder, that folder becomes free before restoring loser).
	if after.Action == "transplant" && before.WinnerPath != "" && after.WinnerPath != "" {
		currentWinner := after.WinnerPath
		if filepath.Clean(after.WinnerPath) != filepath.Clean(before.WinnerPath) {
			if err := moveLibraryFileSafely(after.WinnerPath, before.WinnerPath); err != nil {
				return "", "", fmt.Errorf("moving winner %q back to %q: %w", after.WinnerPath, before.WinnerPath, err)
			}
			if p.cfg.Paths.LibraryDir != "" {
				afterDir := filepath.Dir(after.WinnerPath)
				beforeDir := filepath.Dir(before.WinnerPath)
				if filepath.Clean(afterDir) != filepath.Clean(beforeDir) {
					if !dirHasAudioFiles(afterDir) {
						_ = os.Remove(identity.SidecarPath(afterDir))
					}
					removeEmptyParents(afterDir, p.cfg.Paths.LibraryDir)
				}
				_ = identity.WriteSidecar(beforeDir, op.ForgeID)
			}
			currentWinner = before.WinnerPath
		}
		if before.WinnerTags.EffectiveTitle() != "" || before.WinnerTags.EffectiveAuthor() != "" {
			if _, restoredMeta, err := media.WriteTags(ctx, currentWinner, media.PatchFromMetadata(before.WinnerTags), p.cfg.Safety.SafeTagWrites); err == nil {
				if book, bErr := p.store.GetBook(ctx, op.ForgeID); bErr == nil {
					applyMetadataToBook(&book, restoredMeta)
					if before.WinnerRelPath != "" {
						book.RelativePath = before.WinnerRelPath
					} else {
						book.RelativePath = p.relativePath(currentWinner)
					}
					if st, stErr := os.Stat(currentWinner); stErr == nil {
						book.FileSize = st.Size()
						book.FileMtime = st.ModTime().Unix()
					}
					_, _ = p.store.UpdateBook(ctx, book)
				}
			}
		}
	}

	// 2. Restore loser from Holding -> Duplicates back to its pre-disposition library path.
	if after.HoldingPath != "" && before.LoserPath != "" {
		info, err := os.Stat(after.HoldingPath)
		if err != nil {
			return "", "", fmt.Errorf("holding copy %q unavailable for revert: %w", after.HoldingPath, err)
		}
		if info.IsDir() {
			if err := moveLibraryFolderSafely(after.HoldingPath, before.LoserPath); err != nil {
				return "", "", fmt.Errorf("restoring loser folder %q -> %q: %w", after.HoldingPath, before.LoserPath, err)
			}
			if before.LoserBook != nil {
				_ = identity.WriteSidecar(before.LoserPath, before.LoserBook.ForgeID)
			}
		} else {
			if err := moveLibraryFileSafely(after.HoldingPath, before.LoserPath); err != nil {
				return "", "", fmt.Errorf("restoring loser file %q -> %q: %w", after.HoldingPath, before.LoserPath, err)
			}
			if before.LoserBook != nil {
				_ = identity.WriteSidecar(filepath.Dir(before.LoserPath), before.LoserBook.ForgeID)
			}
		}
		if dupRoot, ok := p.HoldingBucketDir(HoldingBucketDuplicates); ok && dupRoot != "" {
			removeEmptyParents(filepath.Dir(after.HoldingPath), dupRoot)
		}
		if before.LoserBook != nil {
			restored := *before.LoserBook
			restored.Disposition = store.DispositionShelved
			if _, err := p.store.GetBook(ctx, restored.ForgeID); errors.Is(err, store.ErrNotFound) {
				if _, cErr := p.store.CreateBook(ctx, restored); cErr != nil {
					return "", "", fmt.Errorf("recreating restored book %q in SQLite: %w", restored.ForgeID, cErr)
				}
			}
		}
	}

	return op.AfterJSON, op.BeforeJSON, nil
}

func mustJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(data)
}
