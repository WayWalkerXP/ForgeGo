package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// CanonicalBookPair validates two distinct non-empty book IDs and orders them (a < b)
// to satisfy duplicate_ignored_pairs' CHECK (book_id_a < book_id_b) constraint.
func CanonicalBookPair(idA, idB string) (string, string, error) {
	a := strings.TrimSpace(idA)
	b := strings.TrimSpace(idB)
	if a == "" || b == "" {
		return "", "", fmt.Errorf("%w: both book IDs are required", ErrInvalidInput)
	}
	if a == b {
		return "", "", fmt.Errorf("%w: cannot pair a book with itself (%q)", ErrInvalidInput, a)
	}
	if a > b {
		a, b = b, a
	}
	return a, b, nil
}

// AddIgnoredDuplicatePair persists an ignored duplicate pair (ordered book_id_a < book_id_b).
func (s *Store) AddIgnoredDuplicatePair(ctx context.Context, idA, idB string) error {
	a, b, err := CanonicalBookPair(idA, idB)
	if err != nil {
		return err
	}
	now := formatTime(time.Now().UTC())
	if _, err := s.writeDB.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO duplicate_ignored_pairs (book_id_a, book_id_b, created_at)
		VALUES (?, ?, ?)`,
		a, b, now,
	); err != nil {
		return fmt.Errorf("adding ignored duplicate pair (%q, %q): %w", a, b, mapWriteError(err))
	}
	return nil
}

// IsDuplicatePairIgnored reports whether (idA, idB) is recorded in duplicate_ignored_pairs.
func (s *Store) IsDuplicatePairIgnored(ctx context.Context, idA, idB string) (bool, error) {
	a, b, err := CanonicalBookPair(idA, idB)
	if err != nil {
		return false, err
	}
	var one int
	err = s.readDB.QueryRowContext(
		ctx,
		`SELECT 1 FROM duplicate_ignored_pairs WHERE book_id_a = ? AND book_id_b = ?`,
		a, b,
	).Scan(&one)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, fmt.Errorf("checking ignored duplicate pair (%q, %q): %w", a, b, err)
	}
	return true, nil
}

// ListIgnoredDuplicatePairs returns all ignored pairs as canonical [2]string{a, b} keys (a < b).
func (s *Store) ListIgnoredDuplicatePairs(ctx context.Context) (map[[2]string]struct{}, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT book_id_a, book_id_b FROM duplicate_ignored_pairs`)
	if err != nil {
		return nil, fmt.Errorf("listing ignored duplicate pairs: %w", err)
	}
	defer rows.Close()

	out := make(map[[2]string]struct{})
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return nil, fmt.Errorf("scanning ignored duplicate pair: %w", err)
		}
		if a > b {
			a, b = b, a
		}
		out[[2]string{a, b}] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating ignored duplicate pairs: %w", err)
	}
	return out, nil
}

// ReplaceOpenDuplicateGroups atomically replaces all open duplicate_groups (and
// their duplicate_group_members) with the results of a fresh library duplicate scan.
func (s *Store) ReplaceOpenDuplicateGroups(ctx context.Context, groups []DuplicateGroupInput) error {
	now := formatTime(time.Now().UTC())

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin replace duplicate groups tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM duplicate_groups WHERE status = 'open'`); err != nil {
		return fmt.Errorf("clearing previous open duplicate groups: %w", mapWriteError(err))
	}

	groupStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO duplicate_groups
			(match_tier, match_reason, confidence, recommended_book_id, recommend_reason, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 'open', ?, ?)`)
	if err != nil {
		return fmt.Errorf("preparing duplicate_groups insert: %w", err)
	}
	defer groupStmt.Close()

	memberStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO duplicate_group_members
			(group_id, book_id, duration_delta_pct, keep_score)
		VALUES (?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("preparing duplicate_group_members insert: %w", err)
	}
	defer memberStmt.Close()

	for _, g := range groups {
		if len(g.Members) < 2 {
			continue
		}
		if !g.MatchTier.Valid() {
			return fmt.Errorf("%w: invalid match_tier %q", ErrInvalidInput, g.MatchTier)
		}
		conf := min(1.0, max(0.0, g.Confidence))
		var recPtr any
		if strings.TrimSpace(g.RecommendedBookID) != "" {
			recPtr = strings.TrimSpace(g.RecommendedBookID)
		}
		res, err := groupStmt.ExecContext(
			ctx,
			string(g.MatchTier),
			strings.TrimSpace(g.MatchReason),
			conf,
			recPtr,
			strings.TrimSpace(g.RecommendReason),
			now,
			now,
		)
		if err != nil {
			return fmt.Errorf("inserting duplicate group (%s): %w", g.MatchTier, mapWriteError(err))
		}
		gid, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("reading duplicate group id: %w", err)
		}
		for _, m := range g.Members {
			if _, err := memberStmt.ExecContext(ctx, gid, m.BookID, m.DurationDeltaPct, m.KeepScore); err != nil {
				return fmt.Errorf("inserting duplicate group member (%d, %q): %w", gid, m.BookID, mapWriteError(err))
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing duplicate groups replacement: %w", err)
	}
	return nil
}

// CountDuplicateGroups returns live counts of open duplicate groups that still
// have at least 2 active shelved books in SQLite.
func (s *Store) CountDuplicateGroups(ctx context.Context) (DuplicateCounts, error) {
	const q = `
WITH active_groups AS (
	SELECT g.id, g.match_tier, g.updated_at
	FROM duplicate_groups g
	JOIN duplicate_group_members m ON m.group_id = g.id
	JOIN books b ON b.forge_id = m.book_id
	WHERE g.status = 'open' AND b.disposition = 'shelved'
	GROUP BY g.id
	HAVING COUNT(*) >= 2
)
SELECT
	COUNT(*),
	COALESCE(SUM(CASE WHEN match_tier IN ('exact_fingerprint', 'exact_asin', 'exact_author_title') THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN match_tier = 'fuzzy' THEN 1 ELSE 0 END), 0),
	MAX(updated_at)
FROM active_groups`

	var (
		c          DuplicateCounts
		lastUpdRaw sql.NullString
	)
	if err := s.readDB.QueryRowContext(ctx, q).Scan(&c.TotalOpen, &c.ExactOpen, &c.FuzzyOpen, &lastUpdRaw); err != nil {
		return DuplicateCounts{}, fmt.Errorf("counting duplicate groups: %w", err)
	}
	if lastUpdRaw.Valid && strings.TrimSpace(lastUpdRaw.String) != "" {
		if ts, err := parseTime(lastUpdRaw.String); err == nil {
			c.LastUpdatedAt = &ts
		}
	}
	return c, nil
}

// ListDuplicateGroups returns duplicate groups matching filter along with full
// shelved member Book rows (excluding any group that has fallen below 2 shelved books).
func (s *Store) ListDuplicateGroups(ctx context.Context, filter DuplicateGroupFilter) ([]DuplicateGroup, int, error) {
	status := filter.Status
	if status == "" {
		status = DupGroupOpen
	}
	if !status.Valid() {
		return nil, 0, fmt.Errorf("%w: invalid duplicate group status %q", ErrInvalidInput, status)
	}

	where := []string{`g.status = ?`}
	args := []any{string(status)}

	switch strings.ToLower(strings.TrimSpace(filter.Tier)) {
	case "", "all":
	case "exact":
		where = append(where, `g.match_tier IN ('exact_fingerprint', 'exact_asin', 'exact_author_title')`)
	case "fuzzy":
		where = append(where, `g.match_tier = 'fuzzy'`)
	default:
		if t := DuplicateMatchTier(strings.ToLower(strings.TrimSpace(filter.Tier))); t.Valid() {
			where = append(where, `g.match_tier = ?`)
			args = append(args, string(t))
		}
	}

	if q := strings.TrimSpace(filter.Search); q != "" {
		pattern := "%" + q + "%"
		idPattern := "%" + strings.TrimPrefix(q, "~") + "%"
		where = append(where, `EXISTS (
			SELECT 1
			FROM duplicate_group_members sm
			JOIN books sb ON sb.forge_id = sm.book_id
			WHERE sm.group_id = g.id
			  AND sb.disposition = 'shelved'
			  AND (
				sb.author LIKE ? OR sb.title LIKE ? OR sb.subtitle LIKE ?
				OR sb.series LIKE ? OR sb.narrator LIKE ? OR sb.audible_asin LIKE ?
				OR sb.relative_path LIKE ? OR sb.forge_id LIKE ?
			  )
		)`)
		args = append(args, pattern, pattern, pattern, pattern, pattern, pattern, pattern, idPattern)
	}

	whereSQL := strings.Join(where, " AND ")

	// Count total matching groups with >= 2 live shelved members.
	countSQL := `
SELECT COUNT(*) FROM (
	SELECT g.id
	FROM duplicate_groups g
	JOIN duplicate_group_members m ON m.group_id = g.id
	JOIN books b ON b.forge_id = m.book_id
	WHERE ` + whereSQL + ` AND b.disposition = 'shelved'
	GROUP BY g.id
	HAVING COUNT(*) >= 2
)`
	var matchedTotal int
	if err := s.readDB.QueryRowContext(ctx, countSQL, args...).Scan(&matchedTotal); err != nil {
		return nil, 0, fmt.Errorf("counting matching duplicate groups: %w", err)
	}
	if matchedTotal == 0 {
		return nil, 0, nil
	}

	groupQuery := `
SELECT
	g.id, g.match_tier, g.match_reason, g.confidence,
	COALESCE(g.recommended_book_id, ''), g.recommend_reason, g.status,
	g.created_at, g.updated_at
FROM duplicate_groups g
JOIN duplicate_group_members m ON m.group_id = g.id
JOIN books b ON b.forge_id = m.book_id
WHERE ` + whereSQL + ` AND b.disposition = 'shelved'
GROUP BY g.id
HAVING COUNT(*) >= 2
ORDER BY
	CASE g.match_tier
		WHEN 'exact_fingerprint' THEN 1
		WHEN 'exact_asin' THEN 2
		WHEN 'exact_author_title' THEN 3
		ELSE 4
	END ASC,
	g.confidence DESC,
	g.id ASC`

	qArgs := append([]any(nil), args...)
	if filter.Limit > 0 {
		groupQuery += ` LIMIT ?`
		qArgs = append(qArgs, filter.Limit)
		if filter.Offset > 0 {
			groupQuery += ` OFFSET ?`
			qArgs = append(qArgs, filter.Offset)
		}
	}

	rows, err := s.readDB.QueryContext(ctx, groupQuery, qArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("listing duplicate groups: %w", err)
	}
	defer rows.Close()

	groups := make([]DuplicateGroup, 0)
	groupIndex := make(map[int64]int)
	groupIDs := make([]any, 0)
	placeholders := make([]string, 0)

	for rows.Next() {
		var (
			g          DuplicateGroup
			tierRaw    string
			statusRaw  string
			createdRaw string
			updatedRaw string
		)
		if err := rows.Scan(
			&g.ID,
			&tierRaw,
			&g.MatchReason,
			&g.Confidence,
			&g.RecommendedBookID,
			&g.RecommendReason,
			&statusRaw,
			&createdRaw,
			&updatedRaw,
		); err != nil {
			return nil, 0, fmt.Errorf("scanning duplicate group: %w", err)
		}
		g.MatchTier = DuplicateMatchTier(tierRaw)
		g.Status = DuplicateGroupStatus(statusRaw)
		g.CreatedAt, _ = parseTime(createdRaw)
		g.UpdatedAt, _ = parseTime(updatedRaw)

		groupIndex[g.ID] = len(groups)
		groups = append(groups, g)
		groupIDs = append(groupIDs, g.ID)
		placeholders = append(placeholders, "?")
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterating duplicate groups: %w", err)
	}
	if len(groups) == 0 {
		return nil, matchedTotal, nil
	}

	// Load full shelved member book details for the selected page of groups.
	memberQuery := `
SELECT
	m.group_id, m.duration_delta_pct, m.keep_score,
	` + qualifyBookColumns("b") + `
FROM duplicate_group_members m
JOIN books b ON b.forge_id = m.book_id
WHERE m.group_id IN (` + strings.Join(placeholders, ",") + `)
  AND b.disposition = 'shelved'
ORDER BY m.group_id ASC, m.keep_score DESC, b.forge_id ASC`

	mRows, err := s.readDB.QueryContext(ctx, memberQuery, groupIDs...)
	if err != nil {
		return nil, 0, fmt.Errorf("loading duplicate group members: %w", err)
	}
	defer mRows.Close()

	for mRows.Next() {
		var (
			gid   int64
			delta float64
			score int
		)
		b, err := scanDuplicateMemberRow(mRows, &gid, &delta, &score)
		if err != nil {
			return nil, 0, fmt.Errorf("scanning duplicate group member: %w", err)
		}
		idx, ok := groupIndex[gid]
		if !ok {
			continue
		}
		groups[idx].Members = append(groups[idx].Members, DuplicateGroupMember{
			GroupID:          gid,
			Book:             b,
			DurationDeltaPct: delta,
			KeepScore:        score,
			IsRecommended:    b.ForgeID == groups[idx].RecommendedBookID,
		})
	}
	if err := mRows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterating duplicate group members: %w", err)
	}

	// Ensure recommended member is marked and positioned first even if the original
	// recommended book was deleted or un-shelved since the last scan.
	for i := range groups {
		members := groups[i].Members
		if len(members) == 0 {
			continue
		}
		recIdx := -1
		for j := range members {
			if members[j].IsRecommended {
				recIdx = j
				break
			}
		}
		if recIdx < 0 {
			recIdx = 0
			members[0].IsRecommended = true
			groups[i].RecommendedBookID = members[0].Book.ForgeID
		}
		if recIdx > 0 {
			rec := members[recIdx]
			copy(members[1:recIdx+1], members[0:recIdx])
			members[0] = rec
		}
		groups[i].Members = members
	}

	return groups, matchedTotal, nil
}

func qualifyBookColumns(alias string) string {
	cols := strings.Split(bookColumns, ",")
	out := make([]string, 0, len(cols))
	for _, c := range cols {
		trimmed := strings.TrimSpace(c)
		if trimmed != "" {
			out = append(out, alias+"."+trimmed)
		}
	}
	return strings.Join(out, ", ")
}

func scanDuplicateMemberRow(s rowScanner, gid *int64, delta *float64, score *int) (Book, error) {
	var (
		b                Book
		disp             string
		year             sql.NullInt64
		includeInRun     int
		tagStamped       int
		matchConf        sql.NullFloat64
		useAudibleCover  int
		preserveBitrate  int
		hasCover         sql.NullInt64
		chapterCount     sql.NullInt64
		trackCount       sql.NullInt64
		createdRaw       string
		updatedRaw       string
	)
	if err := s.Scan(
		gid,
		delta,
		score,
		&b.ForgeID,
		&b.Fingerprint,
		&b.RelativePath,
		&disp,
		&b.Author,
		&b.Title,
		&b.Subtitle,
		&b.Series,
		&b.SeriesIndex,
		&b.Narrator,
		&year,
		&b.Genre,
		&b.Publisher,
		&b.Language,
		&b.Comment,
		&b.DurationSec,
		&b.BitrateKbps,
		&b.Channels,
		&b.Format,
		&b.AudibleASIN,
		&includeInRun,
		&tagStamped,
		&b.FileSize,
		&b.FileMtime,
		&matchConf,
		&b.RuntimeWarning,
		&b.CoverURL,
		&useAudibleCover,
		&b.DuplicateOf,
		&preserveBitrate,
		&b.ShelfSuffix,
		&b.DuplicateIgnoredOf,
		&hasCover,
		&chapterCount,
		&trackCount,
		&createdRaw,
		&updatedRaw,
	); err != nil {
		return Book{}, err
	}
	b.Disposition = Disposition(disp)
	b.IncludeInRun = includeInRun != 0
	b.TagStamped = tagStamped != 0
	b.UseAudibleCover = useAudibleCover != 0
	b.PreserveBitrate = preserveBitrate != 0
	if year.Valid {
		y := int(year.Int64)
		b.Year = &y
	}
	if matchConf.Valid {
		c := matchConf.Float64
		b.MatchConfidence = &c
	}
	if hasCover.Valid {
		hc := hasCover.Int64 != 0
		b.HasCover = &hc
	}
	if chapterCount.Valid {
		cc := int(chapterCount.Int64)
		b.ChapterCount = &cc
	}
	if trackCount.Valid {
		tc := int(trackCount.Int64)
		b.TrackCount = &tc
	}
	b.CreatedAt, _ = parseTime(createdRaw)
	b.UpdatedAt, _ = parseTime(updatedRaw)
	return b, nil
}
