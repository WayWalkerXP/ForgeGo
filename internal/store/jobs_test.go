package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStore_JobsCRUDAndBookDeleteSetNull(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	// Scan job with nullable forge_id.
	scanJob, err := st.CreateJob(ctx, store.Job{
		Type: store.JobTypeScan,
	})
	if err != nil {
		t.Fatalf("CreateJob scan: %v", err)
	}
	if scanJob.ForgeID != nil || scanJob.Status != store.JobStatusQueued {
		t.Fatalf("unexpected scan job: %+v", scanJob)
	}

	// Transition queued -> running -> failed.
	if err := st.UpdateJobStatus(ctx, scanJob.ID, store.JobStatusRunning, 25.0, nil); err != nil {
		t.Fatalf("UpdateJobStatus running: %v", err)
	}
	running, err := st.GetJob(ctx, scanJob.ID)
	if err != nil {
		t.Fatalf("GetJob running: %v", err)
	}
	if running.StartedAt == nil || running.FinishedAt != nil || running.ProgressPct != 25.0 {
		t.Fatalf("unexpected running job: %+v", running)
	}

	errMsg := "permission denied"
	if err := st.UpdateJobStatus(ctx, scanJob.ID, store.JobStatusFailed, 25.0, &errMsg); err != nil {
		t.Fatalf("UpdateJobStatus failed: %v", err)
	}
	failed, err := st.GetJob(ctx, scanJob.ID)
	if err != nil {
		t.Fatalf("GetJob failed: %v", err)
	}
	if failed.FinishedAt == nil || failed.Error == nil || *failed.Error != errMsg {
		t.Fatalf("unexpected failed job: %+v", failed)
	}

	// Job linked to a book should have forge_id set to NULL on book deletion.
	book, err := st.CreateBook(ctx, store.Book{
		ForgeID:      "01950000-0000-7000-8000-000000000001",
		RelativePath: "incoming/convert-me.mp3",
	})
	if err != nil {
		t.Fatalf("CreateBook: %v", err)
	}
	convJob, err := st.CreateJob(ctx, store.Job{
		ForgeID: &book.ForgeID,
		Type:    store.JobTypeConvert,
	})
	if err != nil {
		t.Fatalf("CreateJob convert: %v", err)
	}

	if err := st.DeleteBook(ctx, book.ForgeID); err != nil {
		t.Fatalf("DeleteBook: %v", err)
	}
	afterDelete, err := st.GetJob(ctx, convJob.ID)
	if err != nil {
		t.Fatalf("GetJob after book delete: %v", err)
	}
	if afterDelete.ForgeID != nil {
		t.Errorf("expected job.ForgeID == nil after ON DELETE SET NULL, got %q", *afterDelete.ForgeID)
	}

	if err := st.UpdateJobStatus(ctx, 999999, store.JobStatusDone, 100, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UpdateJobStatus missing err = %v, want ErrNotFound", err)
	}
}
