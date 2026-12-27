package store

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestSortKeyIgnoreArticle_SQLParity(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "sort_parity.sqlite3"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "leading The", input: "The Martian", want: "martian"},
		{name: "leading An", input: "An Echo of Things to Come", want: "echo of things to come"},
		{name: "leading A", input: "A Memory of Light", want: "memory of light"},
		{name: "extra leading and inner spaces", input: "  The   Way of Kings", want: "way of kings"},
		{name: "trailing spaces too", input: "  a   tale of two cities  ", want: "tale of two cities"},
		{name: "uppercase AN with spaces", input: "AN    ECHO", want: "echo"},
		{name: "hyphenated A-Team not stripped", input: "A-Team", want: "a-team"},
		{name: "Anubis not stripped", input: "Anubis", want: "anubis"},
		{name: "Theater not stripped", input: "Theater", want: "theater"},
		{name: "standalone The not stripped", input: "The", want: "the"},
		{name: "padded standalone The not stripped", input: "  The  ", want: "the"},
		{name: "standalone An not stripped", input: "An", want: "an"},
		{name: "standalone A not stripped", input: "A", want: "a"},
		{name: "empty string", input: "", want: ""},
		{name: "whitespace only", input: "   ", want: ""},
		{name: "single leading article only", input: "The A-Team", want: "a-team"},
		{name: "double article strips once", input: "The The", want: "the"},
		{name: "tie-break base Stand", input: "Stand", want: "stand"},
		{name: "tie-break article The Stand", input: "The Stand", want: "stand"},
	}

	sqlQuery := "SELECT LOWER(" + sqlSortIgnoreArticleExpr("val") + ") FROM (SELECT ? AS val)"
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			goGot := SortKeyIgnoreArticle(tc.input)
			if goGot != tc.want {
				t.Errorf("SortKeyIgnoreArticle(%q) = %q, want %q", tc.input, goGot, tc.want)
			}

			var sqlGot string
			if err := st.readDB.QueryRowContext(ctx, sqlQuery, tc.input).Scan(&sqlGot); err != nil {
				t.Fatalf("SQLite parity query(%q): %v", tc.input, err)
			}
			if sqlGot != goGot {
				t.Errorf("SQL vs Go parity mismatch for %q: sql=%q go=%q", tc.input, sqlGot, goGot)
			}
		})
	}
}

func TestListBooks_ArticleSortSQLGoOrderParityTieBreakAndPagination(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "book_order_parity.sqlite3"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	values := []string{
		"The Martian",
		"An Echo of Things to Come",
		"A Memory of Light",
		"  The   Way of Kings",
		"A-Team",
		"Anubis",
		"Theater",
		"The",
		"A",
		"Stand",
		"The Stand",
		"A Stand",
		"",
		"   ",
	}

	seeded := make([]Book, 0, len(values))
	for i, val := range values {
		b := Book{
			ForgeID:      fmt.Sprintf("01920000-0000-7000-8000-99000000%04d", i+1),
			RelativePath: fmt.Sprintf("lib/book_%02d.m4b", i+1),
			Disposition:  DispositionShelved,
			Author:       "Test Author",
			Title:        val,
			Series:       val,
			SeriesIndex:  "1",
			Format:       "m4b",
		}
		created, err := st.CreateBook(ctx, b)
		if err != nil {
			t.Fatalf("CreateBook(%q): %v", val, err)
		}
		seeded = append(seeded, created)
	}

	sortGo := func(field string, desc bool) []string {
		cp := append([]Book(nil), seeded...)
		sort.Slice(cp, func(i, j int) bool {
			va, vb := cp[i].Title, cp[j].Title
			if field == "series" {
				va, vb = cp[i].Series, cp[j].Series
			}
			if cmp := CompareIgnoreArticleBlanksLast(va, vb, desc); cmp != 0 {
				return cmp < 0
			}
			return cp[i].ForgeID < cp[j].ForgeID
		})
		ids := make([]string, len(cp))
		for i, b := range cp {
			ids[i] = b.ForgeID
		}
		return ids
	}

	for _, field := range []string{"title", "series"} {
		for _, dir := range []string{"asc", "desc"} {
			desc := dir == "desc"
			wantIDs := sortGo(field, desc)

			gotBooks, err := st.ListBooks(ctx, BookFilter{
				Disposition: DispositionShelved,
				SortBy:      field,
				SortDir:     dir,
			})
			if err != nil {
				t.Fatalf("ListBooks(%s %s): %v", field, dir, err)
			}
			gotIDs := make([]string, len(gotBooks))
			for i, b := range gotBooks {
				gotIDs[i] = b.ForgeID
			}
			if !reflect.DeepEqual(gotIDs, wantIDs) {
				t.Fatalf("ListBooks(%s %s) order mismatch:\n got=%v\nwant=%v", field, dir, gotIDs, wantIDs)
			}

			// Verify blank/whitespace values ALWAYS stay at the end in both ASC and DESC.
			n := len(gotBooks)
			valAt := func(b Book) string {
				if field == "series" {
					return b.Series
				}
				return b.Title
			}
			if strings.TrimSpace(valAt(gotBooks[n-1])) != "" || strings.TrimSpace(valAt(gotBooks[n-2])) != "" {
				t.Errorf("%s %s: expected 2 blank entries at the end, got %q and %q", field, dir, valAt(gotBooks[n-2]), valAt(gotBooks[n-1]))
			}

			// Verify deterministic tie-breaking among "A Stand", "Stand", and "The Stand".
			idxA, idxBase, idxThe := -1, -1, -1
			for i, b := range gotBooks {
				switch valAt(b) {
				case "A Stand":
					idxA = i
				case "Stand":
					idxBase = i
				case "The Stand":
					idxThe = i
				}
			}
			if !desc {
				if !(idxA < idxBase && idxBase < idxThe) {
					t.Errorf("%s asc tie-break mismatch: A Stand=%d Stand=%d The Stand=%d", field, idxA, idxBase, idxThe)
				}
			} else {
				if !(idxThe < idxBase && idxBase < idxA) {
					t.Errorf("%s desc tie-break mismatch: The Stand=%d Stand=%d A Stand=%d", field, idxThe, idxBase, idxA)
				}
			}

			// Verify paginated slices concatenate identically to full order.
			var pagedIDs []string
			for offset := 0; offset < len(seeded); offset += 3 {
				page, err := st.ListBooks(ctx, BookFilter{
					Disposition: DispositionShelved,
					SortBy:      field,
					SortDir:     dir,
					Limit:       3,
					Offset:      offset,
				})
				if err != nil {
					t.Fatalf("ListBooks(%s %s offset=%d): %v", field, dir, offset, err)
				}
				for _, b := range page {
					pagedIDs = append(pagedIDs, b.ForgeID)
				}
			}
			if !reflect.DeepEqual(pagedIDs, wantIDs) {
				t.Errorf("paginated %s %s order mismatch:\n got=%v\nwant=%v", field, dir, pagedIDs, wantIDs)
			}
		}
	}
}
