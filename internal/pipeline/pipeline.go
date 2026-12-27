package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

// BookProgress reports both per-book progress (0..100, resetting on each book)
// and overall batch progress (0..100 across all eligible books in the run).
type BookProgress struct {
	BookIndex   int
	BookTotal   int
	ForgeID     string
	Title       string
	BookPercent float64
	JobPercent  float64
}

// RunOptions controls one deterministic pipeline pass.
type RunOptions struct {
	// SkipSettle bypasses the settle wait and min-age guard (useful in tests or attended CLI runs).
	SkipSettle bool
	// DisableShelve stops after producing and tagging outputs in output_dir.
	DisableShelve bool
	// RequireReady restricts processing to incoming books that pass the readiness
	// and core-metadata gate (IsBookReadyForRun). Unready items are held back untouched.
	RequireReady bool
	// EncodeMode overrides automatic mode selection when non-empty.
	EncodeMode media.EncodeMode
	// OnProgress receives live ffmpeg conversion progress callbacks.
	OnProgress media.ProgressFunc
	// OnBookProgress receives structured per-book and overall batch progress updates.
	OnBookProgress func(BookProgress)
}

// BookRunResult reports the outcome for a single processed candidate.
type BookRunResult struct {
	ForgeID           string
	SourcePath        string
	FinalPath         string
	ArchivePath       string
	Converted         bool
	Shelved           bool
	HeldBack          bool
	DuplicateConflict bool
	ConflictID        int64
	OperationIDs      []int64
	Err               error
}

// RunSummary aggregates outcomes across an entire pipeline run.
type RunSummary struct {
	ExtractedArchives []ExtractResult
	Unsettled         []UnsettledCandidate
	HeldBack          []string
	Results           []BookRunResult
	Errors            []string
}

// Pipeline coordinates deterministic audiobook ingestion, conversion, tagging,
// shelving, duplicate FORGE_ID conflict detection, and rollback.
type Pipeline struct {
	cfg     config.Config
	store   *store.Store
	logger  *slog.Logger
	audible *audible.Client

	scanMu      sync.Mutex
	uploadMu    sync.Mutex
	normalizeMu sync.Mutex
	dupScanMu   sync.Mutex
	seriesMu    sync.Mutex

	archMu         sync.Mutex
	archMatchCache map[string]cachedArchiveMatch
}

// New constructs a Pipeline backed by cfg and st.
func New(cfg config.Config, st *store.Store, logger *slog.Logger) *Pipeline {
	if logger == nil {
		logger = slog.Default()
	}
	return &Pipeline{
		cfg:    cfg,
		store:  st,
		logger: logger,
	}
}

// SetAudible attaches an Audible catalog client used by Stage 6 series watchlist syncs.
func (p *Pipeline) SetAudible(client *audible.Client) {
	p.audible = client
}

// Scan inspects incoming_dir for candidates and pending archives without mutating disk.
func (p *Pipeline) Scan() (ScanResult, error) {
	if strings.TrimSpace(p.cfg.Paths.IncomingDir) == "" {
		return ScanResult{}, errors.New("paths.incoming_dir is not configured")
	}
	return Scan(p.cfg.Paths.IncomingDir)
}

// Run executes the deterministic pipeline:
// extract archives -> scan -> settle -> probe -> stamp FORGE_ID & fingerprint ->
// duplicate FORGE_ID check -> convert -> tag -> atomic shelve.
func (p *Pipeline) Run(ctx context.Context, opts RunOptions) (RunSummary, error) {
	if err := p.cfg.EnsureDirs(); err != nil {
		return RunSummary{}, err
	}

	var summary RunSummary

	// Step 1: Discover and safely extract archives inside incoming_dir first.
	initialScan, err := p.Scan()
	if err != nil {
		return summary, fmt.Errorf("initial scan: %w", err)
	}
	summary.Errors = append(summary.Errors, initialScan.Errors...)

	for _, arcPath := range initialScan.Archives {
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		if p.cfg.Paths.ArchiveDir != "" {
			if err := verifySourceMovable(arcPath); err != nil {
				summary.Errors = append(summary.Errors, fmt.Sprintf("preflight %s: %v", filepath.Base(arcPath), err))
				continue
			}
		}
		extracted, err := ExtractArchive(ctx, arcPath, p.cfg.Paths.IncomingDir)
		if err != nil {
			summary.Errors = append(summary.Errors, fmt.Sprintf("extract %s: %v", filepath.Base(arcPath), err))
			continue
		}
		summary.ExtractedArchives = append(summary.ExtractedArchives, extracted)

		// Move processed archive into archive_dir so it is never re-extracted.
		if p.cfg.Paths.ArchiveDir != "" {
			if _, archErr := ArchiveOriginal(arcPath, p.cfg.Paths.IncomingDir, p.cfg.Paths.ArchiveDir); archErr != nil {
				summary.Errors = append(summary.Errors, fmt.Sprintf("archive %s: %v", filepath.Base(arcPath), archErr))
			}
		}
	}

	// Step 2: Scan incoming_dir (including any newly extracted folders).
	scanRes, err := p.Scan()
	if err != nil {
		return summary, fmt.Errorf("post-extract scan: %w", err)
	}
	summary.Errors = append(summary.Errors, scanRes.Errors...)

	// Step 3: Settle check (mtime/size stability + min age).
	candidates := scanRes.Candidates
	if !opts.SkipSettle {
		settleWait := time.Duration(p.cfg.Safety.SettleSeconds * float64(time.Second))
		minAge := time.Duration(p.cfg.Safety.MinAgeSeconds * float64(time.Second))
		split, err := PartitionSettled(ctx, candidates, settleWait, minAge)
		if err != nil {
			return summary, err
		}
		candidates = split.Ready
		summary.Unsettled = split.Pending
	}

	// Pre-filter eligible candidates when RequireReady is active so batch progress
	// reflects the exact count of books actually being processed in this run.
	eligible := candidates
	eligibleMeta := make(map[string]store.Book, len(candidates))
	if opts.RequireReady {
		eligible = make([]Candidate, 0, len(candidates))
		for _, cand := range candidates {
			if book, ok := p.lookupCandidateBook(ctx, cand); ok && IsBookReadyForRun(book, p.cfg.AI.AutoApplyThreshold) {
				eligible = append(eligible, cand)
				eligibleMeta[cand.Path] = book
			} else {
				summary.HeldBack = append(summary.HeldBack, cand.Path)
			}
		}
	}

	// Step 4..7: Process each eligible settled book deterministically.
	totalBooks := len(eligible)
	for i, cand := range eligible {
		if err := ctx.Err(); err != nil {
			return summary, err
		}

		bookInfo := eligibleMeta[cand.Path]
		bookTitle := bookInfo.Title
		if bookTitle == "" {
			bookTitle = filepath.Base(cand.Path)
		}
		bookForgeID := bookInfo.ForgeID

		emitProgress := func(bookPct float64) {
			if opts.OnBookProgress == nil || totalBooks == 0 {
				return
			}
			bp := min(100.0, max(0.0, bookPct))
			jp := ((float64(i) + bp/100.0) / float64(totalBooks)) * 100.0
			opts.OnBookProgress(BookProgress{
				BookIndex:   i + 1,
				BookTotal:   totalBooks,
				ForgeID:     bookForgeID,
				Title:       bookTitle,
				BookPercent: bp,
				JobPercent:  min(100.0, max(0.0, jp)),
			})
		}

		emitProgress(0)
		bookOpts := opts
		if opts.OnBookProgress != nil {
			origProgress := opts.OnProgress
			bookOpts.OnProgress = func(pr media.Progress) {
				if origProgress != nil {
					origProgress(pr)
				}
				emitProgress(pr.Percent)
			}
		}

		res := p.processCandidate(ctx, cand, bookOpts)
		if res.HeldBack {
			summary.HeldBack = append(summary.HeldBack, cand.Path)
			continue
		}
		if res.ForgeID != "" {
			bookForgeID = res.ForgeID
		}
		emitProgress(100)
		summary.Results = append(summary.Results, res)
		if res.Err != nil {
			summary.Errors = append(summary.Errors, fmt.Sprintf("%s: %v", filepath.Base(cand.Path), res.Err))
		}
	}

	return summary, nil
}

// ApplyTagPatch writes tags safely onto filePath, syncs SQLite book metadata,
// and appends an operations_log snapshot for one-click rollback.
func (p *Pipeline) ApplyTagPatch(
	ctx context.Context,
	forgeID string,
	filePath string,
	patch media.TagPatch,
	source store.OperationSource,
	opType store.OperationType,
	modelName string,
	confidence *float64,
) (store.Operation, media.Metadata, error) {
	if opType == "" {
		opType = store.OperationTagWrite
	}
	if source == "" {
		source = store.SourceManual
	}
	// Lazy FORGE_ID stamping: always ensure FORGE_ID is embedded whenever tags are written.
	if patch.ForgeID == nil && identity.IsValidForgeID(forgeID) {
		idCopy := forgeID
		patch.ForgeID = &idCopy
	}

	before, after, err := media.WriteTags(ctx, filePath, patch, p.cfg.Safety.SafeTagWrites)
	if err != nil {
		return store.Operation{}, media.Metadata{}, err
	}

	if book, err := p.store.GetBook(ctx, forgeID); err == nil {
		applyMetadataToBook(&book, after)
		if identity.IsValidForgeID(after.ForgeID) {
			book.TagStamped = true
		}
		if st, statErr := os.Stat(filePath); statErr == nil {
			book.FileSize = st.Size()
			book.FileMtime = st.ModTime().Unix()
		}
		if (book.Disposition == store.DispositionIncoming || book.Disposition == store.DispositionPendingReview) &&
			(source == store.SourceManual || opType == store.OperationAIApply) {
			if dupID, _, collided := p.DetectIncomingCollision(ctx, book); collided {
				book.DuplicateOf = dupID
				book.IncludeInRun = false
			}
		}
		if _, err := p.store.UpdateBook(ctx, book); err != nil {
			return store.Operation{}, media.Metadata{}, fmt.Errorf("updating book metadata in store: %w", err)
		}
	}

	op, err := p.store.RecordOperation(ctx, store.Operation{
		ForgeID:    forgeID,
		Operation:  opType,
		Source:     source,
		ModelName:  modelName,
		Confidence: confidence,
		BeforeJSON: mustJSON(TagSnapshot{Path: filePath, Tags: before}),
		AfterJSON:  mustJSON(TagSnapshot{Path: filePath, Tags: after}),
	})
	if err != nil {
		return store.Operation{}, media.Metadata{}, fmt.Errorf("recording tag operation: %w", err)
	}

	return op, after, nil
}

// ShelveBook moves sourcePath atomically into library_dir using configured
// naming templates, updates SQLite state, and records a revertible move entry.
func (p *Pipeline) ShelveBook(ctx context.Context, forgeID, sourcePath string) (string, store.Operation, error) {
	if !p.cfg.CanShelve() {
		return "", store.Operation{}, errors.New("paths.library_dir is not configured")
	}

	meta, err := media.ReadTags(ctx, sourcePath)
	if err != nil {
		return "", store.Operation{}, fmt.Errorf("reading tags before shelve: %w", err)
	}
	book, err := p.store.GetBook(ctx, forgeID)
	if err != nil {
		return "", store.Operation{}, err
	}
	// Overlay any staged SQLite metadata onto tag values.
	meta = overlayBookMetadata(meta, book)
	if !HasValidCoreMetadata(meta.EffectiveAuthor(), meta.EffectiveTitle()) {
		return "", store.Operation{}, fmt.Errorf("%w: author=%q title=%q", ErrMissingCoreMetadata, meta.EffectiveAuthor(), meta.EffectiveTitle())
	}

	ext := strings.ToLower(filepath.Ext(sourcePath))
	if ext == "" {
		ext = ".m4b"
	}
	desired, err := RenderShelfPathWithSuffix(
		p.cfg.Paths.LibraryDir,
		p.cfg.Naming.ShelfTemplate,
		p.cfg.Naming.FilenameTemplate,
		meta,
		book.ShelfSuffix,
		ext,
	)
	if err != nil {
		return "", store.Operation{}, err
	}

	// Hard ABS invariant: strictly one .m4b per library book directory.
	// Never append " (2)" inside library_dir; instead hold the book as a Duplicate.
	occDir, occFiles := findOccupiedBookDir(p.cfg.Paths.LibraryDir, filepath.Dir(desired))
	_, destStatErr := os.Stat(desired)
	if len(occFiles) > 0 || destStatErr == nil {
		var (
			collidingID  string
			existingPath = desired
		)
		if len(occFiles) > 0 {
			existingPath = occFiles[0]
			if occBook, ok := p.ensureLibraryFolderIndexed(ctx, occDir, occFiles, forgeID); ok {
				collidingID = occBook.ForgeID
			}
		}
		book.IncludeInRun = false
		if collidingID != "" {
			book.DuplicateOf = collidingID
		}
		_, _ = p.store.UpdateBook(ctx, book)
		return "", store.Operation{}, &ShelfCollisionError{
			TargetDir:       filepath.Dir(desired),
			ExistingPath:    existingPath,
			CollidingBookID: collidingID,
		}
	}

	targetPath := desired

	beforeSnap := MoveSnapshot{
		Path:         sourcePath,
		RelativePath: book.RelativePath,
		Disposition:  book.Disposition,
	}

	if err := AtomicMove(sourcePath, targetPath); err != nil {
		return "", store.Operation{}, fmt.Errorf("atomic shelve %q -> %q: %w", sourcePath, targetPath, err)
	}

	// Write hidden .forge_id sidecar alongside every shelved book for consistency and fast re-sync.
	if err := identity.WriteSidecar(filepath.Dir(targetPath), forgeID); err != nil {
		p.logger.Warn("failed writing .forge_id sidecar after shelve", "forge_id", forgeID, "path", targetPath, "err", err)
	}

	relPath := p.relativePath(targetPath)
	book.RelativePath = relPath
	book.Disposition = store.DispositionShelved
	book.IncludeInRun = false
	book.RuntimeWarning = ""
	book.UseAudibleCover = false
	book.DuplicateOf = ""
	book.TagStamped = true
	if st, statErr := os.Stat(targetPath); statErr == nil {
		book.FileSize = st.Size()
		book.FileMtime = st.ModTime().Unix()
	}
	if hc, cc, tc := inspectBookHealthFast(ctx, filepath.Dir(targetPath), targetPath, 1); tc != nil {
		book.HasCover = hc
		book.ChapterCount = cc
		book.TrackCount = tc
	}
	applyMetadataToBook(&book, meta)
	if _, err := p.store.UpdateBook(ctx, book); err != nil {
		return "", store.Operation{}, fmt.Errorf("updating shelved book in store: %w", err)
	}

	afterSnap := MoveSnapshot{
		Path:         targetPath,
		RelativePath: relPath,
		Disposition:  store.DispositionShelved,
	}
	op, err := p.store.RecordOperation(ctx, store.Operation{
		ForgeID:    forgeID,
		Operation:  store.OperationMove,
		Source:     store.SourceAuto,
		BeforeJSON: mustJSON(beforeSnap),
		AfterJSON:  mustJSON(afterSnap),
	})
	if err != nil {
		return "", store.Operation{}, fmt.Errorf("recording shelve operation: %w", err)
	}

	return targetPath, op, nil
}

func (p *Pipeline) processCandidate(ctx context.Context, cand Candidate, opts RunOptions) BookRunResult {
	res := BookRunResult{SourcePath: cand.Path}

	if len(cand.Files) == 0 {
		res.Err = errors.New("candidate has no audio files")
		return res
	}

	// Probe all tracks to gather duration and primary audio stream info.
	var (
		primaryInfo media.AudioInfo
		totalDur    float64
	)
	for i, f := range cand.Files {
		info, err := media.Probe(ctx, f)
		if err != nil {
			res.Err = fmt.Errorf("probe failed: %w", err)
			return res
		}
		if i == 0 {
			primaryInfo = info
		}
		totalDur += info.DurationSec
	}

	// Read tags from the first track.
	meta, err := media.ReadTags(ctx, cand.Files[0])
	if err != nil {
		res.Err = fmt.Errorf("reading tags: %w", err)
		return res
	}

	// Compute partial content hash and fingerprint on the primary audio file.
	partialHash, fileSize, err := identity.PartialFileHash(cand.Files[0])
	if err != nil {
		res.Err = err
		return res
	}
	fingerprint, err := identity.Fingerprint(cand.Files[0], totalDur)
	if err != nil {
		res.Err = err
		return res
	}

	// Discover existing FORGE_ID across candidate tracks, or reconcile via path/fingerprint, or mint UUIDv7.
	forgeID, stampedFresh, err := p.resolveOrMintForgeID(ctx, cand, fingerprint)
	if err != nil {
		res.Err = err
		return res
	}
	res.ForgeID = forgeID
	meta.ForgeID = forgeID

	var (
		hasExistingBook bool
		existingBook    store.Book
	)
	if existing, err := p.store.GetBook(ctx, forgeID); err == nil {
		hasExistingBook = true
		existingBook = existing
		// Overlay staged metadata edited in SQLite (e.g. from Incoming Editor / Audible lookup).
		meta = overlayBookMetadata(meta, existing)
	} else if !errors.Is(err, store.ErrNotFound) {
		res.Err = fmt.Errorf("checking existing book %q: %w", forgeID, err)
		return res
	}

	if opts.RequireReady {
		if !hasExistingBook || !IsBookReadyForRun(existingBook, p.cfg.AI.AutoApplyThreshold) {
			res.HeldBack = true
			return res
		}
	} else if !HasValidCoreMetadata(meta.EffectiveAuthor(), meta.EffectiveTitle()) {
		meta = ensureFallbackTitleAuthor(meta, cand.Path)
	}

	// Duplicate FORGE_ID conflict check against existing tracked books.
	if hasExistingBook {
		existingLivePath, existsOnDisk := p.resolveLiveBookPath(ctx, existingBook.ForgeID)
		if existsOnDisk && !sameCleanPath(existingLivePath, cand.Path) && !sameCleanPath(existingLivePath, cand.Files[0]) {
			conflict, err := p.handleDuplicateConflict(ctx, forgeID, existingLivePath, cand)
			if err != nil {
				res.Err = err
				return res
			}
			res.DuplicateConflict = true
			res.ConflictID = conflict.ID
			res.FinalPath = conflict.PathB
			return res
		}
	} else {
		// Create initial book row in SQLite.
		book := store.Book{
			ForgeID:      forgeID,
			Fingerprint:  fingerprint,
			RelativePath: p.relativePath(cand.Path),
			Disposition:  store.DispositionIncoming,
			DurationSec:  totalDur,
			BitrateKbps:  primaryInfo.BitrateKbps(),
			Channels:     primaryInfo.Channels,
			Format:       strings.TrimPrefix(strings.ToLower(filepath.Ext(cand.Files[0])), "."),
		}
		applyMetadataToBook(&book, meta)
		if _, err := p.store.CreateBook(ctx, book); err != nil {
			res.Err = fmt.Errorf("inserting book %q: %w", forgeID, err)
			return res
		}
	}

	// Pre-conversion shelf & library collision gate: catch duplicates or occupied
	// library_dir folders BEFORE spending CPU on ffmpeg or archiving originals.
	if p.cfg.CanShelve() && !opts.DisableShelve {
		if curBook, getErr := p.store.GetBook(ctx, forgeID); getErr == nil {
			checkBook := curBook
			applyMetadataToBook(&checkBook, meta)
			if dupID, _, collided := p.DetectIncomingCollision(ctx, checkBook); collided {
				curBook.DuplicateOf = dupID
				curBook.IncludeInRun = false
				_, _ = p.store.UpdateBook(ctx, curBook)
				res.HeldBack = true
				return res
			}
		}
	}

	// Decide whether conversion/downcoding to M4B is required before preflight
	// checks so we know which output/archive directories must be writable.
	isSingleM4B := len(cand.Files) == 1 && strings.EqualFold(filepath.Ext(cand.Files[0]), ".m4b")
	mode := opts.EncodeMode
	if mode == "" {
		if hasExistingBook && existingBook.PreserveBitrate {
			mode = media.ModeRemux
		} else if media.DetectDramatic(meta) {
			mode = media.ModeDrama
		} else {
			mode = media.ModeDowncode
		}
	}
	target := media.DecideEncoding(primaryInfo, mode, p.cfg.Encoding.MaxBitrateKbps)
	needsConvert := !isSingleM4B
	if isSingleM4B && (mode == media.ModeDowncode || mode == media.ModeDrama) && !target.Declined {
		// Re-encode an existing M4B whenever the selected downcode/drama rule reduces bitrate or channels.
		if target.BitrateKbps < primaryInfo.NormalizedBitrateKbps() || target.Channels < primaryInfo.Channels {
			needsConvert = true
		}
	}

	// Pre-flight filesystem permission check before spending CPU on ffmpeg or
	// mutating disk so non-writable incoming folders fail fast with zero orphans.
	var shelfSuffix string
	if hasExistingBook {
		shelfSuffix = existingBook.ShelfSuffix
	}
	if err := p.preflightCandidatePermissions(cand, meta, shelfSuffix, needsConvert, opts.DisableShelve); err != nil {
		res.Err = err
		return res
	}

	if _, err := p.store.CreateArtifact(ctx, store.BookArtifact{
		ForgeID:       forgeID,
		ArtifactType:  store.ArtifactSourceFile,
		Path:          cand.Path,
		SizeBytes:     fileSize,
		SHA256Partial: partialHash,
	}); err != nil {
		res.Err = fmt.Errorf("recording source artifact: %w", err)
		return res
	}

	workingPath := cand.Files[0]

	if needsConvert {
		outFilename, err := RenderFilename(p.cfg.Naming.FilenameTemplate, meta, ".m4b")
		if err != nil {
			res.Err = err
			return res
		}
		outDir := p.cfg.Paths.OutputDir
		if outDir == "" {
			outDir = filepath.Dir(cand.Path)
		}
		desiredOut := filepath.Join(outDir, outFilename)
		outPath, err := CollisionSafePath(desiredOut, nil)
		if err != nil {
			res.Err = err
			return res
		}

		bitrate := target.BitrateKbps
		channels := target.Channels
		if target.Declined {
			// If source bitrate is below downcode floor, still convert safely at source bitrate/channels.
			bitrate = max(32, min(primaryInfo.BitrateKbps(), p.cfg.Encoding.MaxBitrateKbps))
			channels = primaryInfo.Channels
		} else if mode == media.ModeRemux && !strings.EqualFold(primaryInfo.Codec, "aac") {
			// Preserve high-bitrate non-AAC sources (MP3/FLAC) within safe AAC encoder bounds.
			maxAAC := 256
			if channels > 1 {
				maxAAC = 320
			}
			srcKbps := primaryInfo.NormalizedBitrateKbps()
			if srcKbps <= 0 {
				srcKbps = primaryInfo.BitrateKbps()
			}
			bitrate = min(max(64, srcKbps), maxAAC)
		}

		var trackOverrides []media.TrackOverride
		var bookDir string
		if cand.IsFolder && len(cand.Files) > 1 {
			bookDir = cand.Path
			trackOverrides = p.reconcileIncomingTrackOverridesForConvert(ctx, forgeID, cand.Path, cand.Files)
		}

		convRes, err := media.ConvertToM4B(ctx, media.ConvertRequest{
			Inputs:           cand.Files,
			BookDir:          bookDir,
			TrackOverrides:   trackOverrides,
			OutputPath:       outPath,
			BitrateKbps:      bitrate,
			Channels:         channels,
			PreferredCodec:   p.cfg.Encoding.PreferredCodec,
			FallbackCodec:    p.cfg.Encoding.FallbackCodec,
			Remux:            target.Remux,
			TotalDurationSec: totalDur,
		}, opts.OnProgress)
		if err != nil {
			res.Err = err
			return res
		}

		workingPath = convRes.OutputPath
		res.Converted = true

		// Archive original input(s) rather than deleting them.
		var archivedAt string
		if p.cfg.Paths.ArchiveDir != "" {
			archivedAt, err = ArchiveOriginal(cand.Path, p.cfg.Paths.IncomingDir, p.cfg.Paths.ArchiveDir)
			if err != nil {
				// Clean up the untagged output M4B so it is never stranded in output_dir
				// while SQLite still points at the original incoming source.
				_ = os.Remove(workingPath)
				res.Converted = false
				res.Err = err
				return res
			}
			res.ArchivePath = archivedAt
		}

		convHash, convSize, _ := identity.PartialFileHash(workingPath)
		_, _ = p.store.CreateArtifact(ctx, store.BookArtifact{
			ForgeID:       forgeID,
			ArtifactType:  store.ArtifactConvertedM4B,
			Path:          workingPath,
			SizeBytes:     convSize,
			SHA256Partial: convHash,
		})

		// Update book format, duration, stream info, and relative path to converted M4B.
		if book, err := p.store.GetBook(ctx, forgeID); err == nil {
			book.Format = "m4b"
			book.DurationSec = convRes.Info.DurationSec
			book.BitrateKbps = convRes.Info.BitrateKbps()
			book.Channels = convRes.Info.Channels
			book.RelativePath = p.relativePath(workingPath)
			_, _ = p.store.UpdateBook(ctx, book)
		}

		convOp, err := p.store.RecordOperation(ctx, store.Operation{
			ForgeID:   forgeID,
			Operation: store.OperationConvert,
			Source:    store.SourceAuto,
			BeforeJSON: mustJSON(ConvertSnapshot{
				SourcePath:  cand.Path,
				Disposition: store.DispositionIncoming,
			}),
			AfterJSON: mustJSON(ConvertSnapshot{
				SourcePath:  cand.Path,
				OutputPath:  workingPath,
				ArchivePath: archivedAt,
				Codec:       convRes.CodecUsed,
				Disposition: store.DispositionIncoming,
			}),
		})
		if err != nil {
			res.Err = fmt.Errorf("recording convert operation: %w", err)
			return res
		}
		res.OperationIDs = append(res.OperationIDs, convOp.ID)

		// Stamp FORGE_ID and normalized metadata onto the newly created M4B.
		tagOp, _, err := p.ApplyTagPatch(
			ctx,
			forgeID,
			workingPath,
			media.PatchFromMetadata(meta),
			store.SourceAuto,
			store.OperationTagWrite,
			"",
			nil,
		)
		if err != nil {
			res.Err = err
			return res
		}
		res.OperationIDs = append(res.OperationIDs, tagOp.ID)

		// If the user opted to use Audible's cover art, download and embed it now.
		embeddedAudibleCover := false
		if hasExistingBook && existingBook.UseAudibleCover && strings.TrimSpace(existingBook.CoverURL) != "" {
			if imgData, _, dlErr := media.DownloadCover(ctx, existingBook.CoverURL, nil); dlErr == nil {
				if embErr := media.EmbedCover(ctx, workingPath, imgData, p.cfg.Safety.SafeTagWrites); embErr != nil {
					p.logger.Warn("failed embedding Audible cover on converted M4B", "forge_id", forgeID, "err", embErr)
				} else {
					embeddedAudibleCover = true
				}
			} else {
				p.logger.Warn("failed downloading Audible cover", "forge_id", forgeID, "url", existingBook.CoverURL, "err", dlErr)
			}
		}
		if !embeddedAudibleCover {
			p.embedStagedCoverArtifact(ctx, forgeID, workingPath)
		}
	} else {
		// Single M4B: stamp FORGE_ID and any staged metadata edits from SQLite.
		if stampedFresh || hasExistingBook {
			patch := media.PatchFromMetadata(meta)
			tagOp, _, err := p.ApplyTagPatch(
				ctx,
				forgeID,
				workingPath,
				patch,
				store.SourceAuto,
				store.OperationTagWrite,
				"",
				nil,
			)
			if err != nil {
				res.Err = err
				return res
			}
			res.OperationIDs = append(res.OperationIDs, tagOp.ID)
		}

		embeddedAudibleCover := false
		if hasExistingBook && existingBook.UseAudibleCover && strings.TrimSpace(existingBook.CoverURL) != "" {
			if imgData, _, dlErr := media.DownloadCover(ctx, existingBook.CoverURL, nil); dlErr == nil {
				if embErr := media.EmbedCover(ctx, workingPath, imgData, p.cfg.Safety.SafeTagWrites); embErr != nil {
					p.logger.Warn("failed embedding Audible cover on M4B", "forge_id", forgeID, "err", embErr)
				} else {
					embeddedAudibleCover = true
				}
			} else {
				p.logger.Warn("failed downloading Audible cover", "forge_id", forgeID, "url", existingBook.CoverURL, "err", dlErr)
			}
		}
		if !embeddedAudibleCover {
			p.embedStagedCoverArtifact(ctx, forgeID, workingPath)
		}

		// Move into output_dir first when configured and not shelving directly from incoming.
		if p.cfg.Paths.OutputDir != "" && (!p.cfg.CanShelve() || opts.DisableShelve) {
			outFilename, err := RenderFilename(p.cfg.Naming.FilenameTemplate, meta, ".m4b")
			if err != nil {
				res.Err = err
				return res
			}
			dest, err := CollisionSafePath(filepath.Join(p.cfg.Paths.OutputDir, outFilename), nil)
			if err != nil {
				res.Err = err
				return res
			}
			beforeSnap := MoveSnapshot{
				Path:         workingPath,
				RelativePath: p.relativePath(workingPath),
				Disposition:  store.DispositionIncoming,
			}
			if err := AtomicMove(workingPath, dest); err != nil {
				res.Err = err
				return res
			}
			workingPath = dest
			if book, err := p.store.GetBook(ctx, forgeID); err == nil {
				book.RelativePath = p.relativePath(workingPath)
				_, _ = p.store.UpdateBook(ctx, book)
			}
			moveOp, err := p.store.RecordOperation(ctx, store.Operation{
				ForgeID:    forgeID,
				Operation:  store.OperationMove,
				Source:     store.SourceAuto,
				BeforeJSON: mustJSON(beforeSnap),
				AfterJSON: mustJSON(MoveSnapshot{
					Path:         workingPath,
					RelativePath: p.relativePath(workingPath),
					Disposition:  store.DispositionIncoming,
				}),
			})
			if err != nil {
				res.Err = err
				return res
			}
			res.OperationIDs = append(res.OperationIDs, moveOp.ID)
		}
	}

	// Step 7: Atomic shelve into library_dir when configured.
	if p.cfg.CanShelve() && !opts.DisableShelve {
		shelvedPath, shelveOp, err := p.ShelveBook(ctx, forgeID, workingPath)
		if err != nil {
			if errors.Is(err, ErrShelfCollision) {
				heldPath := p.holdConvertedFileInIncoming(ctx, forgeID, workingPath)
				p.logger.Warn("held book from shelving due to occupied library folder", "forge_id", forgeID, "path", heldPath, "err", err)
				res.HeldBack = true
				res.FinalPath = heldPath
				return res
			}
			res.Err = err
			return res
		}
		p.cleanupStagedCoverArtifacts(ctx, forgeID)
		_ = p.store.DeleteIncomingTrackOverrides(ctx, forgeID)
		workingPath = shelvedPath
		res.Shelved = true
		res.OperationIDs = append(res.OperationIDs, shelveOp.ID)
	}

	res.FinalPath = workingPath
	return res
}

func (p *Pipeline) lookupCandidateBook(ctx context.Context, cand Candidate) (store.Book, bool) {
	if len(cand.Files) == 0 {
		return store.Book{}, false
	}
	for _, f := range cand.Files {
		if id, err := identity.ReadForgeID(ctx, f); err == nil && identity.IsValidForgeID(id) {
			if b, err := p.store.GetBook(ctx, id); err == nil {
				return b, true
			}
		}
	}
	if cand.IsFolder {
		if id, err := identity.ReadSidecar(cand.Path); err == nil && identity.IsValidForgeID(id) {
			if b, err := p.store.GetBook(ctx, id); err == nil {
				return b, true
			}
		}
	}
	if b, err := p.store.GetBookByRelativePath(ctx, p.relativePath(cand.Path)); err == nil {
		return b, true
	}
	return store.Book{}, false
}

func (p *Pipeline) resolveOrMintForgeID(ctx context.Context, cand Candidate, fingerprint string) (string, bool, error) {
	// 1. Prefer an existing FORGE_ID stamped directly in any audio file of the candidate.
	for _, f := range cand.Files {
		id, err := identity.ReadForgeID(ctx, f)
		if err != nil {
			continue
		}
		if identity.IsValidForgeID(id) {
			return id, false, nil
		}
	}

	// 2. Check .forge_id sidecar if candidate is a folder.
	if cand.IsFolder {
		if id, err := identity.ReadSidecar(cand.Path); err == nil && identity.IsValidForgeID(id) {
			return id, true, nil
		}
	}

	// 3. Reconcile against an existing incoming book at the same relative path.
	if prev, err := p.store.GetBookByRelativePath(ctx, p.relativePath(cand.Path)); err == nil && identity.IsValidForgeID(prev.ForgeID) {
		return prev.ForgeID, !prev.TagStamped, nil
	}

	// 4. If tags were stripped, attempt to recover identity from content fingerprint.
	if matches, err := p.store.FindBooksByFingerprint(ctx, fingerprint); err == nil && len(matches) > 0 {
		return matches[0].ForgeID, true, nil
	}

	// 5. Mint a fresh UUIDv7.
	id, err := identity.NewForgeID()
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}

// DiscardIncomingDuplicate moves an incoming duplicate file or folder safely into
// duplicates_dir (non-destructive) and removes its incoming SQLite record.
func (p *Pipeline) DiscardIncomingDuplicate(ctx context.Context, incomingForgeID string) (string, error) {
	book, err := p.store.GetBook(ctx, incomingForgeID)
	if err != nil {
		return "", err
	}
	if book.Disposition == store.DispositionShelved {
		return "", errors.New("refusing to discard a shelved library book")
	}

	var movedTo string
	if livePath, ok := p.resolveLiveBookPath(ctx, book.ForgeID); ok {
		dupDir := p.cfg.EffectiveDuplicatesDir(p.cfg.Paths.IncomingDir)
		if err := os.MkdirAll(dupDir, 0o755); err != nil {
			return "", fmt.Errorf("creating duplicates directory %q: %w", dupDir, err)
		}
		desired := filepath.Join(dupDir, filepath.Base(livePath))
		setAsidePath, err := CollisionSafePath(desired, nil)
		if err != nil {
			return "", err
		}
		info, statErr := os.Stat(livePath)
		if statErr == nil && info.IsDir() {
			if err := os.Rename(livePath, setAsidePath); err != nil {
				if err := copyDirVerified(livePath, setAsidePath); err != nil {
					return "", fmt.Errorf("moving duplicate folder: %w", err)
				}
				_ = os.RemoveAll(livePath)
			}
		} else {
			if err := AtomicMove(livePath, setAsidePath); err != nil {
				return "", fmt.Errorf("moving duplicate file: %w", err)
			}
		}
		movedTo = setAsidePath
	}

	if err := p.store.DeleteBook(ctx, book.ForgeID); err != nil {
		return movedTo, err
	}
	return movedTo, nil
}

// ReplaceLibraryWithIncoming retires the existing shelved library copy (archiving
// the file if it still exists on disk and deleting its old DB entry), optionally
// carries over curated metadata/cover and bitrate preservation settings, clears the
// duplicate link on the incoming copy, and marks the incoming book ready if its
// core Author/Title metadata is valid.
func (p *Pipeline) ReplaceLibraryWithIncoming(ctx context.Context, incomingForgeID string, opts ...ReplaceDuplicateOptions) (store.Book, string, error) {
	inc, err := p.store.GetBook(ctx, incomingForgeID)
	if err != nil {
		return store.Book{}, "", err
	}
	if inc.DuplicateOf == "" {
		return inc, "", nil
	}

	var opt ReplaceDuplicateOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	var archivedPath string
	if lib, err := p.store.GetBook(ctx, inc.DuplicateOf); err == nil {
		libPath, libExists := p.resolveLiveBookPath(ctx, lib.ForgeID)

		if opt.CopyLibraryTags {
			copyCuratedMetadataFromLibrary(&inc, lib)
			p.stageLibraryCoverIfIncomingMissing(ctx, &inc, lib, libPath, libExists)
		}

		if libExists {
			destRoot := p.cfg.Paths.ArchiveDir
			if destRoot == "" {
				destRoot = p.cfg.EffectiveDuplicatesDir(p.cfg.Paths.IncomingDir)
			}
			if destRoot != "" {
				if err := os.MkdirAll(destRoot, 0o755); err != nil {
					return store.Book{}, "", fmt.Errorf("ensuring archive dir %q: %w", destRoot, err)
				}
				desired := filepath.Join(destRoot, filepath.Base(libPath))
				target, err := CollisionSafePath(desired, nil)
				if err != nil {
					return store.Book{}, "", err
				}
				if err := AtomicMove(libPath, target); err != nil {
					return store.Book{}, "", fmt.Errorf("archiving replaced library book: %w", err)
				}
				archivedPath = target
			}
			// Remove old .forge_id sidecar and any now-empty book parent folders.
			_ = os.Remove(identity.SidecarPath(filepath.Dir(libPath)))
			if p.cfg.Paths.LibraryDir != "" {
				removeEmptyParents(filepath.Dir(libPath), p.cfg.Paths.LibraryDir)
			}
		}
		_ = p.store.ClearDuplicateLinks(ctx, lib.ForgeID)
		if delErr := p.store.DeleteBook(ctx, lib.ForgeID); delErr != nil && !errors.Is(delErr, store.ErrNotFound) {
			return store.Book{}, archivedPath, delErr
		}
	}

	if opt.PreserveBitrate != nil {
		inc.PreserveBitrate = *opt.PreserveBitrate
	}
	inc.DuplicateOf = ""
	inc.DuplicateIgnoredOf = ""
	if HasValidCoreMetadata(inc.Author, inc.Title) {
		inc.IncludeInRun = true
	}
	updated, err := p.store.UpdateBook(ctx, inc)
	if err != nil {
		return store.Book{}, archivedPath, err
	}
	return updated, archivedPath, nil
}

func copyCuratedMetadataFromLibrary(inc *store.Book, lib store.Book) {
	if v := strings.TrimSpace(lib.Author); v != "" {
		inc.Author = v
	}
	if v := strings.TrimSpace(lib.Title); v != "" {
		inc.Title = v
	}
	if v := strings.TrimSpace(lib.Subtitle); v != "" {
		inc.Subtitle = v
	}
	if v := strings.TrimSpace(lib.Series); v != "" {
		inc.Series = v
	}
	if v := strings.TrimSpace(lib.SeriesIndex); v != "" {
		inc.SeriesIndex = v
	}
	if v := strings.TrimSpace(lib.Narrator); v != "" {
		inc.Narrator = v
	}
	if lib.Year != nil && *lib.Year > 0 {
		y := *lib.Year
		inc.Year = &y
	}
	if v := strings.TrimSpace(lib.Genre); v != "" {
		inc.Genre = v
	}
	if v := strings.TrimSpace(lib.Publisher); v != "" {
		inc.Publisher = v
	}
	if v := strings.TrimSpace(lib.Language); v != "" {
		inc.Language = v
	}
	if v := strings.TrimSpace(lib.AudibleASIN); v != "" {
		inc.AudibleASIN = v
	}
	if v := strings.TrimSpace(lib.Comment); v != "" {
		inc.Comment = v
	}
}

func (p *Pipeline) stageLibraryCoverIfIncomingMissing(ctx context.Context, inc *store.Book, lib store.Book, libPath string, libExists bool) {
	if inc == nil {
		return
	}
	// Check if incoming already has an embedded or folder cover.
	if incPath, ok := p.resolveBookPathFromModel(*inc); ok {
		probePath := incPath
		if info, err := os.Stat(incPath); err == nil && info.IsDir() {
			if files := audioFilesInDir(incPath); len(files) > 0 {
				probePath = files[0]
			}
		}
		if data, _, err := media.ExtractCoverOrFolder(ctx, probePath); err == nil && len(data) > 0 {
			return
		}
	}

	if libExists && p.cfg.Paths.StateDir != "" {
		if imgData, mime, err := media.ExtractCoverOrFolder(ctx, libPath); err == nil && len(imgData) > 0 {
			coverExt := ".jpg"
			if strings.EqualFold(mime, "image/png") {
				coverExt = ".png"
			}
			stagedDir := filepath.Join(p.cfg.Paths.StateDir, "staged_covers")
			if mkErr := os.MkdirAll(stagedDir, 0o755); mkErr == nil {
				stagedPath := filepath.Join(stagedDir, inc.ForgeID+coverExt)
				if wrErr := os.WriteFile(stagedPath, imgData, 0o644); wrErr == nil {
					_, _ = p.store.CreateArtifact(ctx, store.BookArtifact{
						ForgeID:      inc.ForgeID,
						ArtifactType: store.ArtifactCover,
						Path:         stagedPath,
						SizeBytes:    int64(len(imgData)),
					})
					return
				}
			}
		}
	}

	if strings.TrimSpace(lib.CoverURL) != "" && strings.TrimSpace(inc.CoverURL) == "" {
		inc.CoverURL = lib.CoverURL
		inc.UseAudibleCover = true
	}
}

func (p *Pipeline) embedStagedCoverArtifact(ctx context.Context, forgeID, workingPath string) {
	artifacts, err := p.store.ListArtifactsByBook(ctx, forgeID)
	if err != nil || len(artifacts) == 0 {
		return
	}
	var coverPath string
	for i := len(artifacts) - 1; i >= 0; i-- {
		if artifacts[i].ArtifactType == store.ArtifactCover {
			if _, statErr := os.Stat(artifacts[i].Path); statErr == nil {
				coverPath = artifacts[i].Path
				break
			}
		}
	}
	if coverPath == "" {
		return
	}
	// Only embed staged cover when the M4B doesn't already have embedded artwork.
	if data, _, err := media.ExtractCover(ctx, workingPath); err == nil && len(data) > 0 {
		return
	}
	imgData, err := os.ReadFile(coverPath)
	if err != nil || len(imgData) == 0 {
		return
	}
	if embErr := media.EmbedCover(ctx, workingPath, imgData, p.cfg.Safety.SafeTagWrites); embErr != nil {
		p.logger.Warn("failed embedding staged cover artifact", "forge_id", forgeID, "cover", coverPath, "err", embErr)
	}
}

func (p *Pipeline) cleanupStagedCoverArtifacts(ctx context.Context, forgeID string) {
	if strings.TrimSpace(p.cfg.Paths.StateDir) == "" {
		return
	}
	stagedPrefix := filepath.Clean(filepath.Join(p.cfg.Paths.StateDir, "staged_covers")) + string(filepath.Separator)
	artifacts, err := p.store.ListArtifactsByBook(ctx, forgeID)
	if err != nil {
		return
	}
	for _, a := range artifacts {
		if a.ArtifactType != store.ArtifactCover {
			continue
		}
		if strings.HasPrefix(filepath.Clean(a.Path), stagedPrefix) {
			_ = os.Remove(a.Path)
			_ = p.store.DeleteArtifact(ctx, a.ID)
		}
	}
}

func (p *Pipeline) holdConvertedFileInIncoming(ctx context.Context, forgeID, workingPath string) string {
	heldPath := workingPath
	if inDir := strings.TrimSpace(p.cfg.Paths.IncomingDir); inDir != "" {
		cleanIn := filepath.Clean(inDir) + string(filepath.Separator)
		if !strings.HasPrefix(filepath.Clean(workingPath), cleanIn) {
			desired := filepath.Join(inDir, filepath.Base(workingPath))
			if dest, err := CollisionSafePath(desired, nil); err == nil {
				if mvErr := AtomicMove(workingPath, dest); mvErr == nil {
					heldPath = dest
				}
			}
		}
	}
	if book, err := p.store.GetBook(ctx, forgeID); err == nil {
		book.RelativePath = p.relativePath(heldPath)
		book.Disposition = store.DispositionIncoming
		book.IncludeInRun = false
		if st, statErr := os.Stat(heldPath); statErr == nil {
			book.FileSize = st.Size()
			book.FileMtime = st.ModTime().Unix()
		}
		_, _ = p.store.UpdateBook(ctx, book)
	}
	return heldPath
}

func (p *Pipeline) handleDuplicateConflict(ctx context.Context, forgeID, existingPath string, cand Candidate) (store.DuplicateConflict, error) {
	dupDir := p.cfg.EffectiveDuplicatesDir(p.cfg.Paths.IncomingDir)
	if err := os.MkdirAll(dupDir, 0o755); err != nil {
		return store.DuplicateConflict{}, fmt.Errorf("creating duplicates directory %q: %w", dupDir, err)
	}

	desired := filepath.Join(dupDir, filepath.Base(cand.Path))
	setAsidePath, err := CollisionSafePath(desired, nil)
	if err != nil {
		return store.DuplicateConflict{}, err
	}

	if cand.IsFolder {
		if err := os.Rename(cand.Path, setAsidePath); err != nil {
			if err := copyDirVerified(cand.Path, setAsidePath); err != nil {
				return store.DuplicateConflict{}, fmt.Errorf("setting aside duplicate folder: %w", err)
			}
			_ = os.RemoveAll(cand.Path)
		}
	} else {
		if err := AtomicMove(cand.Path, setAsidePath); err != nil {
			return store.DuplicateConflict{}, fmt.Errorf("setting aside duplicate file: %w", err)
		}
	}

	conflict, err := p.store.CreateDuplicateConflict(ctx, store.DuplicateConflict{
		ForgeID: forgeID,
		PathA:   existingPath,
		PathB:   setAsidePath,
	})
	if err != nil {
		return store.DuplicateConflict{}, fmt.Errorf("recording duplicate conflict: %w", err)
	}

	p.logger.Warn("duplicate FORGE_ID detected", "forge_id", forgeID, "existing", existingPath, "set_aside", setAsidePath)
	return conflict, nil
}

func (p *Pipeline) resolveLiveBookPath(ctx context.Context, forgeID string) (string, bool) {
	book, err := p.store.GetBook(ctx, forgeID)
	if err != nil {
		return "", false
	}
	return p.resolveBookPathFromModel(book)
}

func (p *Pipeline) resolveBookPathFromModel(book store.Book) (string, bool) {
	if book.RelativePath == "" {
		return "", false
	}

	var candidates []string
	if filepath.IsAbs(book.RelativePath) {
		candidates = append(candidates, book.RelativePath)
	} else {
		if p.cfg.Paths.LibraryDir != "" {
			candidates = append(candidates, filepath.Join(p.cfg.Paths.LibraryDir, book.RelativePath))
		}
		if p.cfg.Paths.OutputDir != "" {
			candidates = append(candidates, filepath.Join(p.cfg.Paths.OutputDir, book.RelativePath))
		}
		if p.cfg.Paths.IncomingDir != "" {
			candidates = append(candidates, filepath.Join(p.cfg.Paths.IncomingDir, book.RelativePath))
		}
	}

	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return filepath.Clean(c), true
		}
	}
	return "", false
}

func (p *Pipeline) relativePath(absPath string) string {
	clean := filepath.Clean(absPath)
	for _, root := range []string{p.cfg.Paths.LibraryDir, p.cfg.Paths.OutputDir, p.cfg.Paths.IncomingDir} {
		if root == "" {
			continue
		}
		if rel, err := filepath.Rel(root, clean); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return clean
}

func applyMetadataToBook(book *store.Book, meta media.Metadata) {
	if author := meta.EffectiveAuthor(); author != "" {
		book.Author = author
	}
	if title := meta.EffectiveTitle(); title != "" {
		book.Title = title
	}
	book.Subtitle = meta.Subtitle
	book.Series = meta.Series
	book.SeriesIndex = meta.SeriesIndex
	book.Narrator = meta.Narrator
	book.Year = meta.Year
	book.Genre = meta.Genre
	book.Publisher = meta.Publisher
	book.Language = meta.Language
	book.AudibleASIN = meta.AudibleASIN
	book.Comment = meta.Comment
}

// overlayBookMetadata merges non-empty staged SQLite metadata onto tag metadata
// so edits made in Incoming (before conversion) are preserved when writing final M4B tags.
func overlayBookMetadata(base media.Metadata, b store.Book) media.Metadata {
	out := base
	if strings.TrimSpace(b.ForgeID) != "" {
		out.ForgeID = b.ForgeID
	}
	if strings.TrimSpace(b.Author) != "" {
		out.Author = strings.TrimSpace(b.Author)
		out.AlbumArtist = strings.TrimSpace(b.Author)
	}
	if strings.TrimSpace(b.Title) != "" {
		out.Title = strings.TrimSpace(b.Title)
		out.Album = strings.TrimSpace(b.Title)
	}
	if strings.TrimSpace(b.Subtitle) != "" {
		out.Subtitle = strings.TrimSpace(b.Subtitle)
	}
	if strings.TrimSpace(b.Series) != "" {
		out.Series = strings.TrimSpace(b.Series)
	}
	if strings.TrimSpace(b.SeriesIndex) != "" {
		out.SeriesIndex = strings.TrimSpace(b.SeriesIndex)
	}
	if strings.TrimSpace(b.Narrator) != "" {
		out.Narrator = strings.TrimSpace(b.Narrator)
	}
	if b.Year != nil && *b.Year > 0 {
		y := *b.Year
		out.Year = &y
	}
	if strings.TrimSpace(b.Genre) != "" {
		out.Genre = strings.TrimSpace(b.Genre)
	}
	if strings.TrimSpace(b.Publisher) != "" {
		out.Publisher = strings.TrimSpace(b.Publisher)
	}
	if strings.TrimSpace(b.Language) != "" {
		out.Language = strings.TrimSpace(b.Language)
	}
	if strings.TrimSpace(b.AudibleASIN) != "" {
		out.AudibleASIN = strings.TrimSpace(b.AudibleASIN)
	}
	if strings.TrimSpace(b.Comment) != "" {
		out.Comment = strings.TrimSpace(b.Comment)
	}
	return out
}

func ensureFallbackTitleAuthor(meta media.Metadata, sourcePath string) media.Metadata {
	base := filepath.Base(sourcePath)
	ext := filepath.Ext(base)
	stem := strings.TrimSpace(strings.TrimSuffix(base, ext))
	if stem == "" {
		stem = "Unknown Title"
	}

	if meta.EffectiveTitle() == "" {
		if author, title, ok := strings.Cut(stem, " - "); ok && strings.TrimSpace(author) != "" && strings.TrimSpace(title) != "" {
			if meta.EffectiveAuthor() == "" {
				meta.Author = strings.TrimSpace(author)
			}
			meta.Album = strings.TrimSpace(title)
			meta.Title = strings.TrimSpace(title)
		} else {
			meta.Album = stem
			meta.Title = stem
		}
	}
	if meta.EffectiveAuthor() == "" {
		meta.Author = "Unknown Author"
	}
	return meta
}

func sameCleanPath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}
