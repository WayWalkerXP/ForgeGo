package jobs_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/store"
)

func openJobsStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "jobs.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestRunner_SeparateSemaphoresAndLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openJobsStore(t)
	bus := jobs.NewEventBus()
	defer bus.Close()

	runner := jobs.NewRunner(config.ConcurrencyConfig{
		FFmpegWorkers: 1,
		IOWorkers:     2,
		AIWorkers:     2,
	}, st, bus, nil)
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = runner.Shutdown(shutdownCtx)
	}()

	eventsCh, unsub := bus.Subscribe(64)
	defer unsub()

	ffmpegStarted := make(chan struct{})
	releaseFFmpeg := make(chan struct{})
	var ffmpegConcurrent atomic.Int32
	var ffmpegMaxSeen atomic.Int32

	// Job 1 occupies the single FFmpeg semaphore slot.
	job1, done1, err := runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeConvert,
		Fn: func(ctx context.Context, report jobs.ProgressReporter) error {
			cur := ffmpegConcurrent.Add(1)
			defer ffmpegConcurrent.Add(-1)
			if cur > ffmpegMaxSeen.Load() {
				ffmpegMaxSeen.Store(cur)
			}
			close(ffmpegStarted)
			report(50)
			<-releaseFFmpeg
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Submit job1: %v", err)
	}
	<-ffmpegStarted

	// Job 2 also needs FFmpeg slot, so it must wait until job1 finishes.
	_, done2, err := runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeConvert,
		Fn: func(ctx context.Context, report jobs.ProgressReporter) error {
			cur := ffmpegConcurrent.Add(1)
			defer ffmpegConcurrent.Add(-1)
			if cur > ffmpegMaxSeen.Load() {
				ffmpegMaxSeen.Store(cur)
			}
			report(100)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Submit job2: %v", err)
	}

	// Job 3 is an AI job on LaneAI — it MUST run immediately even while LaneFFmpeg is saturated!
	_, doneAI, err := runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeAIClean,
		Fn: func(ctx context.Context, report jobs.ProgressReporter) error {
			report(100)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Submit ai job: %v", err)
	}

	select {
	case out := <-doneAI:
		if out.Status != store.JobStatusDone || out.Err != nil {
			t.Fatalf("AI job outcome = %+v, want done", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("AI job blocked behind saturated FFmpeg lane")
	}

	close(releaseFFmpeg)
	out1 := <-done1
	out2 := <-done2
	if out1.Status != store.JobStatusDone || out2.Status != store.JobStatusDone {
		t.Fatalf("unexpected ffmpeg job outcomes: %+v, %+v", out1, out2)
	}
	if ffmpegMaxSeen.Load() != 1 {
		t.Errorf("FFmpeg max concurrency = %d, want 1", ffmpegMaxSeen.Load())
	}

	persisted, err := st.GetJob(ctx, job1.ID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if persisted.Status != store.JobStatusDone || persisted.ProgressPct != 100.0 || persisted.StartedAt == nil || persisted.FinishedAt == nil {
		t.Errorf("unexpected persisted job1: %+v", persisted)
	}

	// Verify events arrived on EventBus.
	var sawProgress, sawCompleted bool
	for len(eventsCh) > 0 {
		evt := <-eventsCh
		if evt.JobID == job1.ID && evt.Type == jobs.EventJobProgress {
			sawProgress = true
		}
		if evt.JobID == job1.ID && evt.Type == jobs.EventJobCompleted {
			sawCompleted = true
		}
	}
	if !sawProgress || !sawCompleted {
		t.Errorf("expected progress=%v and completed=%v events for job1", sawProgress, sawCompleted)
	}
}

func TestRunner_CancelFailureAndPanicRecovery(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openJobsStore(t)
	runner := jobs.NewRunner(config.ConcurrencyConfig{FFmpegWorkers: 1, IOWorkers: 2, AIWorkers: 1}, st, nil, nil)
	defer func() { _ = runner.Shutdown(context.Background()) }()

	// Cancellation.
	started := make(chan struct{})
	jCancel, doneCancel, err := runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeScan,
		Fn: func(ctx context.Context, _ jobs.ProgressReporter) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
	})
	if err != nil {
		t.Fatalf("Submit cancel job: %v", err)
	}
	<-started
	if !runner.Cancel(jCancel.ID) {
		t.Fatal("Cancel returned false for active job")
	}
	outCancel := <-doneCancel
	if outCancel.Status != store.JobStatusCancelled {
		t.Errorf("cancelled status = %q, want cancelled", outCancel.Status)
	}

	// Failure.
	_, doneFail, err := runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeProbe,
		Fn: func(context.Context, jobs.ProgressReporter) error {
			return errors.New("corrupt header")
		},
	})
	if err != nil {
		t.Fatalf("Submit fail job: %v", err)
	}
	outFail := <-doneFail
	if outFail.Status != store.JobStatusFailed {
		t.Errorf("failed status = %q, want failed", outFail.Status)
	}

	// Panic recovery.
	_, donePanic, err := runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeShelve,
		Fn: func(context.Context, jobs.ProgressReporter) error {
			panic("unexpected nil deref")
		},
	})
	if err != nil {
		t.Fatalf("Submit panic job: %v", err)
	}
	outPanic := <-donePanic
	if outPanic.Status != store.JobStatusFailed || outPanic.Err == nil {
		t.Errorf("panic outcome = %+v, want failed with error", outPanic)
	}
}
