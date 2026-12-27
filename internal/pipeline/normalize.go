package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

// EntitySummaryItem represents one distinct Author, Series, or Narrator value
// across shelved library books along with near-duplicate grouping metadata.
type EntitySummaryItem struct {
	Name            string `json:"name"`
	BookCount       int    `json:"book_count"`
	SimilarityKey   string `json:"similarity_key"`
	IsVariantGroup  bool   `json:"is_variant_group"`
	GroupSize       int    `json:"group_size"`
	GroupIndex      int    `json:"group_index"` // 0-based position within its variant group
	SuggestedTarget string `json:"suggested_target,omitempty"`
}

// EntityListResult summarizes distinct shelved entities and near-duplicate groups.
type EntityListResult struct {
	Kind               store.EntityKind    `json:"kind"`
	TotalDistinct      int                 `json:"total_distinct"`
	VariantGroupCount  int                 `json:"variant_group_count"`
	VariantEntityCount int                 `json:"variant_entity_count"`
	Items              []EntitySummaryItem `json:"items"`
}

// BatchNormalizeRequest requests renaming/merging one or more source entity names
// into a single canonical target name across shelved library books.
type BatchNormalizeRequest struct {
	Kind    store.EntityKind `json:"kind"`
	Sources []string         `json:"sources"`
	Target  string           `json:"target"`
}

// NormalizeSamplePreview previews one affected book's before/after path and field change.
type NormalizeSamplePreview struct {
	ForgeID       string `json:"forge_id"`
	Title         string `json:"title"`
	CurrentValue  string `json:"current_value"`
	TargetValue   string `json:"target_value"`
	CurrentPath   string `json:"current_path"`
	CanonicalPath string `json:"canonical_path"`
	WillMove      bool   `json:"will_move"`
}

// BatchNormalizePreview reports the exact impact before triggering a batch normalize job.
type BatchNormalizePreview struct {
	Kind                 store.EntityKind         `json:"kind"`
	Sources              []string                 `json:"sources"`
	Target               string                   `json:"target"`
	TotalMatched         int                      `json:"total_matched"`
	AffectedCount        int                      `json:"affected_count"`
	AlreadyCanonical     int                      `json:"already_canonical"`
	WillMoveCount        int                      `json:"will_move_count"`
	Samples              []NormalizeSamplePreview `json:"samples"`
	AffectedBooks        []store.Book             `json:"-"`
}

// NormalizeBookOutcome records the outcome for one book in a batch normalize run.
type NormalizeBookOutcome struct {
	ForgeID     string `json:"forge_id"`
	Title       string `json:"title"`
	BeforePath  string `json:"before_path"`
	AfterPath   string `json:"after_path,omitempty"`
	Moved       bool   `json:"moved"`
	OperationID int64  `json:"operation_id,omitempty"`
	Err         string `json:"error,omitempty"`
}

// BatchNormalizeSummary aggregates outcomes across all affected books in one job.
type BatchNormalizeSummary struct {
	Kind     store.EntityKind       `json:"kind"`
	Sources  []string               `json:"sources"`
	Target   string                 `json:"target"`
	Total    int                    `json:"total"`
	Updated  int                    `json:"updated"`
	Moved    int                    `json:"moved"`
	Failed   int                    `json:"failed"`
	Outcomes []NormalizeBookOutcome `json:"outcomes"`
	Failures []string               `json:"failures,omitempty"`
}

// EntitySimilarityKey normalizes case, punctuation, whitespace, ampersands,
// apostrophes, and initial spacing (e.g. "J.R.R. Tolkien", "J. R. R. Tolkien",
// "J R R Tolkien", and "JRR Tolkien" all map to "jrr tolkien") to surface
// near-duplicate entity groups.
func EntitySimilarityKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	repl := strings.NewReplacer(
		"’", "'",
		"‘", "'",
		"`", "'",
		"“", `"`,
		"”", `"`,
		"–", " ",
		"—", " ",
		"&", " and ",
	)
	s = repl.Replace(s)

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\'':
			// Strip apostrophes so O'Brien and OBrien group together.
			continue
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteByte(' ')
		}
	}

	tokens := strings.Fields(b.String())
	if len(tokens) == 0 {
		return ""
	}

	// Collapse consecutive 1-rune letter initials (e.g. ["j", "r", "r", "tolkien"] -> ["jrr", "tolkien"]).
	merged := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); {
		if isSingleLetterToken(tokens[i]) {
			j := i
			var run strings.Builder
			for j < len(tokens) && isSingleLetterToken(tokens[j]) {
				run.WriteString(tokens[j])
				j++
			}
			merged = append(merged, run.String())
			i = j
			continue
		}
		merged = append(merged, tokens[i])
		i++
	}
	return strings.Join(merged, " ")
}

func isSingleLetterToken(tok string) bool {
	runes := []rune(tok)
	return len(runes) == 1 && unicode.IsLetter(runes[0])
}

// ListLibraryEntities returns distinct shelved Author, Series, or Narrator values
// grouped with near-duplicate hints, optionally filtered by search substring or
// restricted to near-duplicate variant clusters.
func (p *Pipeline) ListLibraryEntities(ctx context.Context, kind store.EntityKind, search string, duplicatesOnly bool) (EntityListResult, error) {
	if !kind.Valid() {
		return EntityListResult{}, fmt.Errorf("%w: invalid entity kind %q", store.ErrInvalidInput, kind)
	}
	raw, err := p.store.ListDistinctShelvedEntities(ctx, kind)
	if err != nil {
		return EntityListResult{}, err
	}

	type groupBucket struct {
		key       string
		members   []store.DistinctEntityCount
		totalCnt  int
		suggested string
	}
	buckets := make(map[string]*groupBucket, len(raw))
	for _, it := range raw {
		key := EntitySimilarityKey(it.Name)
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(it.Name))
		}
		bk, ok := buckets[key]
		if !ok {
			bk = &groupBucket{key: key}
			buckets[key] = bk
		}
		bk.members = append(bk.members, it)
		bk.totalCnt += it.BookCount
	}

	variantGroupCount := 0
	variantEntityCount := 0
	allGroups := make([]*groupBucket, 0, len(buckets))
	for _, bk := range buckets {
		// Pick the most popular variant (tie-break: longer punctuated form, then alphabetical) as suggested target.
		sort.Slice(bk.members, func(i, j int) bool {
			if bk.members[i].BookCount != bk.members[j].BookCount {
				return bk.members[i].BookCount > bk.members[j].BookCount
			}
			if len(bk.members[i].Name) != len(bk.members[j].Name) {
				return len(bk.members[i].Name) > len(bk.members[j].Name)
			}
			return strings.ToLower(bk.members[i].Name) < strings.ToLower(bk.members[j].Name)
		})
		bk.suggested = bk.members[0].Name
		if len(bk.members) > 1 {
			variantGroupCount++
			variantEntityCount += len(bk.members)
		}
		allGroups = append(allGroups, bk)
	}

	// Sort variant groups first (largest group book count first), then alphabetical singletons.
	// Series entities ignore leading English articles ("A", "An", "The"); Authors and Narrators do not.
	sort.Slice(allGroups, func(i, j int) bool {
		vi := len(allGroups[i].members) > 1
		vj := len(allGroups[j].members) > 1
		if vi != vj {
			return vi
		}
		if vi && allGroups[i].totalCnt != allGroups[j].totalCnt {
			return allGroups[i].totalCnt > allGroups[j].totalCnt
		}
		if kind == store.EntitySeries {
			if cmp := store.CompareIgnoreArticle(allGroups[i].suggested, allGroups[j].suggested); cmp != 0 {
				return cmp < 0
			}
		}
		return allGroups[i].key < allGroups[j].key
	})

	q := strings.ToLower(strings.TrimSpace(search))
	items := make([]EntitySummaryItem, 0, len(raw))
	for _, bk := range allGroups {
		isGroup := len(bk.members) > 1
		if duplicatesOnly && !isGroup {
			continue
		}
		if q != "" {
			// Include the entire variant group if any member or the similarity key matches search.
			matched := strings.Contains(bk.key, q)
			if !matched {
				for _, m := range bk.members {
					if strings.Contains(strings.ToLower(m.Name), q) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}
		for idx, m := range bk.members {
			items = append(items, EntitySummaryItem{
				Name:            m.Name,
				BookCount:       m.BookCount,
				SimilarityKey:   bk.key,
				IsVariantGroup:  isGroup,
				GroupSize:       len(bk.members),
				GroupIndex:      idx,
				SuggestedTarget: bk.suggested,
			})
		}
	}

	return EntityListResult{
		Kind:               kind,
		TotalDistinct:      len(raw),
		VariantGroupCount:  variantGroupCount,
		VariantEntityCount: variantEntityCount,
		Items:              items,
	}, nil
}

// PreviewBatchNormalize computes the exact set of shelved books that will be
// modified and/or moved by a batch entity rename/merge before triggering the job.
func (p *Pipeline) PreviewBatchNormalize(ctx context.Context, req BatchNormalizeRequest) (BatchNormalizePreview, error) {
	cleanSources, target, err := validateBatchNormalizeRequest(req)
	if err != nil {
		return BatchNormalizePreview{}, err
	}

	books, err := p.store.ListShelvedBooksByEntityValues(ctx, req.Kind, cleanSources)
	if err != nil {
		return BatchNormalizePreview{}, err
	}

	preview := BatchNormalizePreview{
		Kind:         req.Kind,
		Sources:      cleanSources,
		Target:       target,
		TotalMatched: len(books),
	}

	for _, b := range books {
		curVal := bookEntityValue(b, req.Kind)
		nextBook := applyBookEntityValue(b, req.Kind, target)
		storedRel := StoredBookRelativePath(b.RelativePath, p.cfg.Paths.LibraryDir)
		canonRel, ok := CanonicalBookRelativePath(nextBook, p.cfg.Naming.ShelfTemplate, p.cfg.Naming.FilenameTemplate)
		willMove := ok && storedRel != canonRel

		// Skip books that already carry the exact target value AND already live at the canonical path.
		if curVal == target && !willMove {
			preview.AlreadyCanonical++
			continue
		}

		preview.AffectedBooks = append(preview.AffectedBooks, b)
		if willMove {
			preview.WillMoveCount++
		}
		if len(preview.Samples) < 10 {
			preview.Samples = append(preview.Samples, NormalizeSamplePreview{
				ForgeID:       b.ForgeID,
				Title:         b.Title,
				CurrentValue:  curVal,
				TargetValue:   target,
				CurrentPath:   storedRel,
				CanonicalPath: canonRel,
				WillMove:      willMove,
			})
		}
	}
	preview.AffectedCount = len(preview.AffectedBooks)
	return preview, nil
}

// BatchNormalizeEntities immediately executes an Author, Series, or Narrator
// batch rename/merge across matching shelved books with per-book pre-flight
// writability checks, tag writes, canonical disk moves, empty-parent pruning,
// SQLite updates, operations_log recording, and strict per-book fault isolation.
func (p *Pipeline) BatchNormalizeEntities(
	ctx context.Context,
	req BatchNormalizeRequest,
	onBookProgress func(BookProgress),
) (BatchNormalizeSummary, error) {
	if !p.cfg.CanShelve() {
		return BatchNormalizeSummary{}, errors.New("paths.library_dir is not configured")
	}
	absLib, err := filepath.Abs(p.cfg.Paths.LibraryDir)
	if err != nil {
		return BatchNormalizeSummary{}, fmt.Errorf("resolving library_dir: %w", err)
	}
	if info, statErr := os.Stat(absLib); statErr != nil || !info.IsDir() {
		return BatchNormalizeSummary{}, fmt.Errorf("library_dir %q is unavailable", absLib)
	}

	p.normalizeMu.Lock()
	defer p.normalizeMu.Unlock()

	preview, err := p.PreviewBatchNormalize(ctx, req)
	if err != nil {
		return BatchNormalizeSummary{}, err
	}

	summary := BatchNormalizeSummary{
		Kind:     preview.Kind,
		Sources:  preview.Sources,
		Target:   preview.Target,
		Total:    len(preview.AffectedBooks),
		Outcomes: make([]NormalizeBookOutcome, 0, len(preview.AffectedBooks)),
	}

	total := len(preview.AffectedBooks)
	for i, b := range preview.AffectedBooks {
		if err := ctx.Err(); err != nil {
			return summary, err
		}

		title := strings.TrimSpace(b.Title)
		if title == "" {
			title = filepath.Base(b.RelativePath)
		}
		if onBookProgress != nil && total > 0 {
			onBookProgress(BookProgress{
				BookIndex:   i + 1,
				BookTotal:   total,
				ForgeID:     b.ForgeID,
				Title:       title,
				BookPercent: 10,
				JobPercent:  (float64(i) / float64(total)) * 100.0,
			})
		}

		outcome := p.normalizeOneLibraryBook(ctx, absLib, b, preview.Kind, preview.Target)
		summary.Outcomes = append(summary.Outcomes, outcome)
		if outcome.Err != "" {
			summary.Failed++
			summary.Failures = append(summary.Failures, fmt.Sprintf("%s: %s", title, outcome.Err))
		} else {
			summary.Updated++
			if outcome.Moved {
				summary.Moved++
			}
		}

		if onBookProgress != nil && total > 0 {
			onBookProgress(BookProgress{
				BookIndex:   i + 1,
				BookTotal:   total,
				ForgeID:     b.ForgeID,
				Title:       title,
				BookPercent: 100,
				JobPercent:  (float64(i+1) / float64(total)) * 100.0,
			})
		}
	}

	return summary, nil
}

func (p *Pipeline) normalizeOneLibraryBook(
	ctx context.Context,
	absLib string,
	b store.Book,
	kind store.EntityKind,
	targetName string,
) NormalizeBookOutcome {
	title := strings.TrimSpace(b.Title)
	if title == "" {
		title = filepath.Base(b.RelativePath)
	}
	outcome := NormalizeBookOutcome{
		ForgeID:    b.ForgeID,
		Title:      title,
		BeforePath: b.RelativePath,
	}

	recordFailure := func(srcPath string, failErr error) NormalizeBookOutcome {
		outcome.Err = failErr.Error()
		beforeMeta := overlayBookMetadata(media.Metadata{}, b)
		op, opErr := p.store.RecordOperation(ctx, store.Operation{
			ForgeID:   b.ForgeID,
			Operation: store.OperationNormalizeFailed,
			Source:    store.SourceManual,
			BeforeJSON: mustJSON(NormalizeSnapshot{
				Path:         srcPath,
				RelativePath: b.RelativePath,
				Tags:         beforeMeta,
			}),
			AfterJSON: mustJSON(NormalizeFailureSnapshot{
				Path:         srcPath,
				RelativePath: b.RelativePath,
				Kind:         string(kind),
				Target:       targetName,
				Error:        failErr.Error(),
			}),
		})
		if opErr == nil {
			outcome.OperationID = op.ID
		}
		return outcome
	}

	target, err := p.InspectBookDiskTarget(b)
	if err != nil {
		return recordFailure(b.RelativePath, err)
	}
	if !target.Exists {
		return recordFailure(b.RelativePath, fmt.Errorf("book file missing on disk (%s)", b.RelativePath))
	}

	srcFile := target.Path
	srcDir := filepath.Dir(srcFile)
	isMultiFile := false
	var bookAudioFiles []string
	if target.IsFolder {
		srcDir = target.Path
		bookAudioFiles = audioFilesInDir(srcDir)
		if len(bookAudioFiles) == 0 {
			return recordFailure(srcDir, fmt.Errorf("book folder %q contains no audio files", srcDir))
		}
		srcFile = bookAudioFiles[0]
		isMultiFile = len(bookAudioFiles) > 1
	} else {
		bookAudioFiles = audioFilesInDir(srcDir)
		if len(bookAudioFiles) > 1 {
			isMultiFile = true
		} else {
			bookAudioFiles = []string{srcFile}
		}
	}

	if !isStrictlyWithinDir(srcFile, absLib) {
		return recordFailure(srcFile, fmt.Errorf("%w: %q is outside library_dir", ErrPathOutsideRoots, srcFile))
	}

	nextBook := applyBookEntityValue(b, kind, targetName)
	nextMeta := overlayBookMetadata(media.Metadata{}, nextBook)
	if !HasValidCoreMetadata(nextMeta.EffectiveAuthor(), nextMeta.EffectiveTitle()) {
		return recordFailure(srcFile, fmt.Errorf("%w: author=%q title=%q", ErrMissingCoreMetadata, nextMeta.EffectiveAuthor(), nextMeta.EffectiveTitle()))
	}

	ext := strings.ToLower(filepath.Ext(srcFile))
	if ext == "" {
		ext = ".m4b"
	}
	renderedPath, err := RenderShelfPathWithSuffix(
		absLib,
		p.cfg.Naming.ShelfTemplate,
		p.cfg.Naming.FilenameTemplate,
		nextMeta,
		nextBook.ShelfSuffix,
		ext,
	)
	if err != nil {
		return recordFailure(srcFile, fmt.Errorf("rendering canonical path: %w", err))
	}

	destFile := renderedPath
	destDir := filepath.Dir(destFile)
	if isMultiFile {
		destFile = filepath.Join(destDir, filepath.Base(srcFile))
	}
	needsMove := filepath.Clean(srcFile) != filepath.Clean(destFile)
	if isMultiFile {
		needsMove = filepath.Clean(srcDir) != filepath.Clean(destDir)
	}

	// Step 1: Pre-flight writability + collision checks BEFORE mutating tags or moving anything.
	moveSubject := srcFile
	if isMultiFile {
		moveSubject = srcDir
	}
	if err := verifySourceMovable(moveSubject); err != nil {
		return recordFailure(srcFile, err)
	}
	if needsMove {
		ancestor, err := deepestExistingDirWithinRoot(destDir, absLib)
		if err != nil {
			return recordFailure(srcFile, err)
		}
		if err := probeDirWritable(ancestor); err != nil {
			return recordFailure(srcFile, err)
		}
		if err := checkNormalizeDestinationAvailable(absLib, srcFile, srcDir, destFile, destDir, isMultiFile); err != nil {
			return recordFailure(srcFile, err)
		}
	}

	// Step 2: Rewrite embedded tags via internal/media/tags.go (handlers_book_edit.go conventions).
	patch := buildNormalizeTagPatch(b, kind, targetName)
	var (
		beforePrimary media.Metadata
		afterPrimary  media.Metadata
	)
	if !isMultiFile {
		beforePrimary, afterPrimary, err = media.WriteTags(ctx, srcFile, patch, p.cfg.Safety.SafeTagWrites)
		if err != nil {
			return recordFailure(srcFile, fmt.Errorf("rewriting embedded tags: %w", err))
		}
	} else {
		// Update the normalized field across all tracks in the multi-file book folder,
		// rolling back already-written tracks if any track fails.
		type writtenTrack struct {
			path   string
			before media.Metadata
		}
		written := make([]writtenTrack, 0, len(bookAudioFiles))
		for idx, tf := range bookAudioFiles {
			bef, aft, wErr := media.WriteTags(ctx, tf, patch, p.cfg.Safety.SafeTagWrites)
			if wErr != nil {
				for j := len(written) - 1; j >= 0; j-- {
					_, _, _ = media.WriteTags(ctx, written[j].path, media.PatchFromMetadata(written[j].before), p.cfg.Safety.SafeTagWrites)
				}
				return recordFailure(tf, fmt.Errorf("rewriting embedded tags on %s: %w", filepath.Base(tf), wErr))
			}
			written = append(written, writtenTrack{path: tf, before: bef})
			if idx == 0 {
				beforePrimary = bef
				afterPrimary = aft
			}
		}
	}

	// Step 3: Move file/folder safely to canonical destination & prune empty parent directories.
	finalFile := srcFile
	finalDir := srcDir
	if needsMove {
		var moveErr error
		if !isMultiFile {
			moveErr = moveLibraryFileSafely(srcFile, destFile)
		} else {
			moveErr = moveLibraryFolderSafely(srcDir, destDir)
		}
		if moveErr != nil {
			// Roll back embedded tags so disk and SQLite remain strictly consistent.
			if !isMultiFile {
				if _, _, revErr := media.WriteTags(ctx, srcFile, media.PatchFromMetadata(beforePrimary), p.cfg.Safety.SafeTagWrites); revErr != nil {
					// If tag rollback failed, keep SQLite synchronized with what is on disk.
					syncBook := b
					applyMetadataToBook(&syncBook, afterPrimary)
					if st, stErr := os.Stat(srcFile); stErr == nil {
						syncBook.FileSize = st.Size()
						syncBook.FileMtime = st.ModTime().Unix()
					}
					_, _ = p.store.UpdateBook(ctx, syncBook)
				}
			}
			return recordFailure(srcFile, fmt.Errorf("moving to canonical path %q: %w", destFile, moveErr))
		}

		finalFile = destFile
		finalDir = destDir
		outcome.Moved = true

		// Update .forge_id sidecar and clean up empty parent folders strictly below library_dir.
		if !isMultiFile {
			if filepath.Clean(srcDir) != filepath.Clean(destDir) {
				if !dirHasAudioFiles(srcDir) {
					_ = os.Remove(identity.SidecarPath(srcDir))
				}
				removeEmptyParents(srcDir, absLib)
			}
		} else {
			removeEmptyParents(filepath.Dir(srcDir), absLib)
		}
		if err := identity.WriteSidecar(finalDir, b.ForgeID); err != nil {
			p.logger.Warn("failed writing .forge_id sidecar after normalize move", "forge_id", b.ForgeID, "dir", finalDir, "err", err)
		}
	} else {
		_ = identity.WriteSidecar(finalDir, b.ForgeID)
	}

	// Step 4: Update SQLite books row to match new metadata and final disk path.
	relFinal := p.relativePath(finalFile)
	if rel, relErr := filepath.Rel(absLib, finalFile); relErr == nil {
		relFinal = filepath.ToSlash(rel)
	}
	nextBook.RelativePath = relFinal
	nextBook.TagStamped = true
	if st, statErr := os.Stat(finalFile); statErr == nil {
		nextBook.FileSize = st.Size()
		nextBook.FileMtime = st.ModTime().Unix()
	}
	if _, err := p.store.UpdateBook(ctx, nextBook); err != nil {
		return recordFailure(finalFile, fmt.Errorf("updating book in SQLite after move: %w", err))
	}

	// Step 5: Record before/after metadata and paths in operations_log.
	op, err := p.store.RecordOperation(ctx, store.Operation{
		ForgeID:   b.ForgeID,
		Operation: store.OperationNormalize,
		Source:    store.SourceManual,
		BeforeJSON: mustJSON(NormalizeSnapshot{
			Path:         srcFile,
			RelativePath: b.RelativePath,
			Tags:         beforePrimary,
		}),
		AfterJSON: mustJSON(NormalizeSnapshot{
			Path:         finalFile,
			RelativePath: relFinal,
			Tags:         afterPrimary,
		}),
	})
	if err != nil {
		p.logger.Warn("failed recording normalize operation", "forge_id", b.ForgeID, "err", err)
	} else {
		outcome.OperationID = op.ID
	}

	outcome.AfterPath = relFinal
	return outcome
}

func validateBatchNormalizeRequest(req BatchNormalizeRequest) ([]string, string, error) {
	if !req.Kind.Valid() {
		return nil, "", fmt.Errorf("%w: unsupported entity kind %q (expected author, series, or narrator)", store.ErrInvalidInput, req.Kind)
	}
	target := strings.TrimSpace(req.Target)
	if target == "" {
		return nil, "", fmt.Errorf("%w: target canonical name is required", store.ErrInvalidInput)
	}
	if req.Kind == store.EntityAuthor && !HasValidCoreMetadata(target, "PlaceholderCheckTitle") {
		return nil, "", fmt.Errorf("%w: target author %q is a disallowed placeholder", store.ErrInvalidInput, target)
	}

	cleaned := make([]string, 0, len(req.Sources))
	seen := make(map[string]struct{}, len(req.Sources))
	for _, s := range req.Sources {
		t := strings.TrimSpace(s)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		cleaned = append(cleaned, t)
	}
	if len(cleaned) == 0 {
		return nil, "", fmt.Errorf("%w: select at least one source entity name", store.ErrInvalidInput)
	}
	return cleaned, target, nil
}

func bookEntityValue(b store.Book, kind store.EntityKind) string {
	switch kind {
	case store.EntityAuthor:
		return strings.TrimSpace(b.Author)
	case store.EntitySeries:
		return strings.TrimSpace(b.Series)
	case store.EntityNarrator:
		return strings.TrimSpace(b.Narrator)
	default:
		return ""
	}
}

func applyBookEntityValue(b store.Book, kind store.EntityKind, target string) store.Book {
	out := b
	switch kind {
	case store.EntityAuthor:
		out.Author = target
	case store.EntitySeries:
		out.Series = target
	case store.EntityNarrator:
		out.Narrator = target
	}
	return out
}

func buildNormalizeTagPatch(b store.Book, kind store.EntityKind, targetName string) media.TagPatch {
	strPtr := func(v string) *string { return &v }
	idCopy := b.ForgeID
	patch := media.TagPatch{
		ForgeID: &idCopy,
	}
	switch kind {
	case store.EntityAuthor:
		patch.Author = strPtr(targetName)
		patch.AlbumArtist = strPtr(targetName)
	case store.EntitySeries:
		patch.Series = strPtr(targetName)
	case store.EntityNarrator:
		patch.Narrator = strPtr(targetName)
	}
	return patch
}

// checkNormalizeDestinationAvailable verifies destFile/destDir is not occupied by
// another book while permitting same-book filename updates and case-only renames.
func checkNormalizeDestinationAvailable(absLib, srcFile, srcDir, destFile, destDir string, isMultiFile bool) error {
	srcInfo, _ := os.Stat(srcFile)
	srcDirInfo, _ := os.Stat(srcDir)

	if !isMultiFile {
		if dstInfo, err := os.Stat(destFile); err == nil {
			if srcInfo == nil || !os.SameFile(srcInfo, dstInfo) {
				return fmt.Errorf("%w: destination %q already exists", ErrShelfCollision, destFile)
			}
		}
	}

	if filepath.Clean(srcDir) == filepath.Clean(destDir) {
		return nil
	}

	if occDir, occFiles := findOccupiedBookDir(absLib, destDir); len(occFiles) > 0 {
		occDirInfo, _ := os.Stat(occDir)
		isSameDir := srcDirInfo != nil && occDirInfo != nil && os.SameFile(srcDirInfo, occDirInfo)
		if !isSameDir {
			for _, f := range occFiles {
				fi, fiErr := os.Stat(f)
				if fiErr == nil && srcInfo != nil && os.SameFile(srcInfo, fi) {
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

func moveLibraryFileSafely(srcFile, destFile string) error {
	srcInfo, err := os.Stat(srcFile)
	if err != nil {
		return err
	}
	if dstInfo, dstErr := os.Stat(destFile); dstErr == nil {
		if !os.SameFile(srcInfo, dstInfo) {
			return fmt.Errorf("%w: %q", ErrDestinationExists, destFile)
		}
		// Case-only rename on a case-insensitive filesystem: hop through a temp name.
		if err := os.MkdirAll(filepath.Dir(destFile), 0o755); err != nil {
			return err
		}
		tmpFile, err := os.CreateTemp(filepath.Dir(srcFile), ".forge-rename-*")
		if err != nil {
			return err
		}
		tmpPath := tmpFile.Name()
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		if err := os.Rename(srcFile, tmpPath); err != nil {
			return err
		}
		if err := os.Rename(tmpPath, destFile); err != nil {
			_ = os.Rename(tmpPath, srcFile)
			return err
		}
		return nil
	}
	return AtomicMove(srcFile, destFile)
}

func moveLibraryFolderSafely(srcDir, destDir string) error {
	if err := os.MkdirAll(filepath.Dir(destDir), 0o755); err != nil {
		return err
	}
	srcInfo, err := os.Stat(srcDir)
	if err != nil {
		return err
	}
	if dstInfo, dstErr := os.Stat(destDir); dstErr == nil {
		if !os.SameFile(srcInfo, dstInfo) {
			return fmt.Errorf("%w: %q", ErrDestinationExists, destDir)
		}
		// Case-only directory rename on a case-insensitive filesystem.
		tmpDir, err := os.MkdirTemp(filepath.Dir(srcDir), ".forge-rename-*")
		if err != nil {
			return err
		}
		_ = os.Remove(tmpDir)
		if err := os.Rename(srcDir, tmpDir); err != nil {
			return err
		}
		if err := os.Rename(tmpDir, destDir); err != nil {
			_ = os.Rename(tmpDir, srcDir)
			return err
		}
		return nil
	}

	if err := os.Rename(srcDir, destDir); err == nil {
		return nil
	}
	if err := copyDirVerified(srcDir, destDir); err != nil {
		_ = os.RemoveAll(destDir)
		return err
	}
	if err := os.RemoveAll(srcDir); err != nil {
		return err
	}
	return nil
}
