package store_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "forge.sqlite3")
	st, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("store.Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	return st
}

func TestOpen_WALModeAndForeignKeys(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	if err := st.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	mode, err := st.JournalMode(ctx)
	if err != nil {
		t.Fatalf("JournalMode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("JournalMode = %q, want %q", mode, "wal")
	}

	fk, err := st.ForeignKeysEnabled(ctx)
	if err != nil {
		t.Fatalf("ForeignKeysEnabled: %v", err)
	}
	if !fk {
		t.Fatal("expected PRAGMA foreign_keys = ON")
	}
}

func TestOpen_InMemoryAndValidation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	if _, err := store.Open(ctx, ""); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("Open empty path err = %v, want ErrInvalidInput", err)
	}

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("Open :memory:: %v", err)
	}
	defer st.Close()

	ver, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if ver != 11 {
		t.Fatalf("SchemaVersion = %d, want 11", ver)
	}
}

func TestStore_ConcurrentWALReadsAndWrites(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	const (
		writerWorkers = 8
		booksPerWrite = 20
		readerWorkers = 8
	)

	var (
		wg     sync.WaitGroup
		errCh  = make(chan error, writerWorkers+readerWorkers)
		doneCh = make(chan struct{})
	)

	// Start concurrent reader goroutines continuously querying while writers hammer WAL.
	for r := range readerWorkers {
		wg.Add(1)
		go func(readerID int) {
			defer wg.Done()
			for {
				select {
				case <-doneCh:
					return
				default:
				}
				if _, err := st.ListBooks(ctx, store.BookFilter{Limit: 25}); err != nil {
					errCh <- fmt.Errorf("reader %d ListBooks: %w", readerID, err)
					return
				}
				if _, err := st.ListRecentOperations(ctx, 20); err != nil {
					errCh <- fmt.Errorf("reader %d ListRecentOperations: %w", readerID, err)
					return
				}
				if _, err := st.ListJobs(ctx, store.JobFilter{Limit: 20}); err != nil {
					errCh <- fmt.Errorf("reader %d ListJobs: %w", readerID, err)
					return
				}
			}
		}(r)
	}

	// Start concurrent writer goroutines inserting books, operations, proposals, and jobs.
	var writerWG sync.WaitGroup
	for w := range writerWorkers {
		writerWG.Add(1)
		go func(workerID int) {
			defer writerWG.Done()
			for i := range booksPerWrite {
				forgeID := fmt.Sprintf("01900000-0000-7000-8000-%04d%08d", workerID, i)
				_, err := st.CreateBook(ctx, store.Book{
					ForgeID:      forgeID,
					Fingerprint:  fmt.Sprintf("fp-%d-%d", workerID, i),
					RelativePath: fmt.Sprintf("incoming/worker-%d/book-%d.m4b", workerID, i),
					Disposition:  store.DispositionIncoming,
					Author:       fmt.Sprintf("Author %d", workerID),
					Title:        fmt.Sprintf("Book %d-%d", workerID, i),
					Format:       "m4b",
				})
				if err != nil {
					errCh <- fmt.Errorf("writer %d CreateBook %d: %w", workerID, i, err)
					return
				}
				if _, err := st.RecordOperation(ctx, store.Operation{
					ForgeID:    forgeID,
					Operation:  store.OperationTagWrite,
					Source:     store.SourceAuto,
					BeforeJSON: `{"title":""}`,
					AfterJSON:  `{"title":"normalized"}`,
				}); err != nil {
					errCh <- fmt.Errorf("writer %d RecordOperation %d: %w", workerID, i, err)
					return
				}
				if _, err := st.CreateJob(ctx, store.Job{
					ForgeID: &forgeID,
					Type:    store.JobTypeProbe,
					Status:  store.JobStatusDone,
				}); err != nil {
					errCh <- fmt.Errorf("writer %d CreateJob %d: %w", workerID, i, err)
					return
				}
			}
		}(w)
	}

	writerWG.Wait()
	close(doneCh)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent WAL failure: %v", err)
	}

	books, err := st.ListBooks(ctx, store.BookFilter{})
	if err != nil {
		t.Fatalf("ListBooks: %v", err)
	}
	wantTotal := writerWorkers * booksPerWrite
	if len(books) != wantTotal {
		t.Fatalf("total books = %d, want %d", len(books), wantTotal)
	}
}

func TestStore_MultiConnectionWALConcurrency(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "shared-wal.sqlite3")

	// Simulate two separate processes (e.g. `forge serve` and `forge cli`) sharing the WAL database.
	stA, err := store.Open(ctx, dbPath, store.WithBusyTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("open stA: %v", err)
	}
	defer stA.Close()

	stB, err := store.Open(ctx, dbPath, store.WithBusyTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("open stB: %v", err)
	}
	defer stB.Close()

	const perClient = 30
	var wg sync.WaitGroup
	errCh := make(chan error, 4)

	writeLoop := func(label string, st *store.Store) {
		defer wg.Done()
		for i := range perClient {
			id := fmt.Sprintf("01910000-0000-7000-8000-%s%06d", label, i)
			if _, err := st.CreateBook(ctx, store.Book{
				ForgeID:      id,
				RelativePath: fmt.Sprintf("%s/book-%d.m4b", label, i),
				Disposition:  store.DispositionIncoming,
				Title:        fmt.Sprintf("Title %s-%d", label, i),
			}); err != nil {
				errCh <- fmt.Errorf("client %s write %d: %w", label, i, err)
				return
			}
			if _, err := st.ListBooks(ctx, store.BookFilter{Limit: 10}); err != nil {
				errCh <- fmt.Errorf("client %s read %d: %w", label, i, err)
				return
			}
		}
	}

	wg.Add(2)
	go writeLoop("aaaa", stA)
	go writeLoop("bbbb", stB)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("multi-store WAL error: %v", err)
	}

	all, err := stA.ListBooks(ctx, store.BookFilter{})
	if err != nil {
		t.Fatalf("ListBooks from stA: %v", err)
	}
	if len(all) != perClient*2 {
		t.Fatalf("total books = %d, want %d", len(all), perClient*2)
	}
}
