package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStore_AudibleCacheCRUDAndExpiration(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	now := time.Now().UTC().Truncate(time.Microsecond)
	err := st.PutAudibleCache(ctx, store.AudibleCacheEntry{
		CacheKey:    "asin:us:B002V0QUOA",
		Kind:        "asin",
		Region:      "us",
		PayloadJSON: `{"asin":"B002V0QUOA","title":"Pawn of Prophecy"}`,
		FetchedAt:   now,
		ExpiresAt:   now.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("PutAudibleCache: %v", err)
	}

	got, err := st.GetAudibleCache(ctx, "asin:us:B002V0QUOA", now.Add(time.Hour))
	if err != nil {
		t.Fatalf("GetAudibleCache unexpired: %v", err)
	}
	if got.Region != "us" || got.Kind != "asin" {
		t.Errorf("unexpected cache entry: %+v", got)
	}

	// Expired lookup returns ErrNotFound.
	if _, err := st.GetAudibleCache(ctx, "asin:us:B002V0QUOA", now.Add(25*time.Hour)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetAudibleCache expired err = %v, want ErrNotFound", err)
	}

	pruned, err := st.PruneExpiredAudibleCache(ctx, now.Add(25*time.Hour))
	if err != nil {
		t.Fatalf("PruneExpiredAudibleCache: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("pruned = %d, want 1", pruned)
	}
}
