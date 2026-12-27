package store

import "strings"

// SortKeyIgnoreArticle returns a case-folded sort key with at most one leading
// English article ("the ", "an ", or "a ") and any extra spaces after it
// stripped. Inputs without at least one space following the article (e.g.
// "A-Team", "Anubis", "Theater", "The", "A") are preserved intact.
func SortKeyIgnoreArticle(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, "the "):
		return strings.TrimLeft(lower[4:], " \t\r\n")
	case strings.HasPrefix(lower, "an "):
		return strings.TrimLeft(lower[3:], " \t\r\n")
	case strings.HasPrefix(lower, "a "):
		return strings.TrimLeft(lower[2:], " \t\r\n")
	default:
		return lower
	}
}

// CompareIgnoreArticle compares two strings ignoring a single leading English
// article ("A", "An", "The"), with a deterministic secondary tie-breaker on
// the case-folded trimmed original string (so "Stand" < "The Stand").
func CompareIgnoreArticle(a, b string) int {
	ka, kb := SortKeyIgnoreArticle(a), SortKeyIgnoreArticle(b)
	if ka != kb {
		return strings.Compare(ka, kb)
	}
	oa := strings.ToLower(strings.TrimSpace(a))
	ob := strings.ToLower(strings.TrimSpace(b))
	return strings.Compare(oa, ob)
}

// CompareIgnoreArticleBlanksLast compares two strings ignoring leading English
// articles while always keeping empty/whitespace-only values at the end in
// both ascending and descending directions.
func CompareIgnoreArticleBlanksLast(a, b string, desc bool) int {
	ta, tb := strings.TrimSpace(a), strings.TrimSpace(b)
	ea, eb := ta == "", tb == ""
	if ea != eb {
		if ea {
			return 1
		}
		return -1
	}
	if ea && eb {
		return 0
	}
	cmp := CompareIgnoreArticle(ta, tb)
	if desc {
		return -cmp
	}
	return cmp
}

const sqlSortIgnoreArticleTemplate = `CASE ` +
	`WHEN LOWER(TRIM({{col}})) LIKE 'the %' THEN LTRIM(SUBSTR(TRIM({{col}}), 5)) ` +
	`WHEN LOWER(TRIM({{col}})) LIKE 'an %' THEN LTRIM(SUBSTR(TRIM({{col}}), 4)) ` +
	`WHEN LOWER(TRIM({{col}})) LIKE 'a %' THEN LTRIM(SUBSTR(TRIM({{col}}), 3)) ` +
	`ELSE TRIM({{col}}) ` +
	`END`

func sqlSortIgnoreArticleExpr(col string) string {
	return strings.ReplaceAll(sqlSortIgnoreArticleTemplate, "{{col}}", col)
}

// sqlSortIgnoreArticle returns a SQLite ORDER BY expression matching
// SortKeyIgnoreArticle semantics with case-insensitive collation.
func sqlSortIgnoreArticle(col string) string {
	return sqlSortIgnoreArticleExpr(col) + " COLLATE NOCASE"
}
