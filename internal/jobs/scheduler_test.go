package jobs_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/jobs"
)

func TestScheduler_PeriodicExecutionAndCleanStop(t *testing.T) {
	t.Parallel()

	sched := jobs.NewScheduler(nil)
	var runs atomic.Int32
	hitTarget := make(chan struct{})

	err := sched.Register(jobs.ScheduledTask{
		Name:           "periodic-scan",
		Interval:       15 * time.Millisecond,
		RunImmediately: true,
		Fn: func(ctx context.Context) error {
			if runs.Add(1) == 3 {
				close(hitTarget)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	sched.Start(context.Background())
	select {
	case <-hitTarget:
	case <-time.After(2 * time.Second):
		t.Fatalf("scheduler only ran %d times before timeout", runs.Load())
	}

	sched.Stop()
	afterStop := runs.Load()
	time.Sleep(40 * time.Millisecond)
	if runs.Load() != afterStop {
		t.Errorf("scheduler kept firing after Stop(): %d -> %d", afterStop, runs.Load())
	}
}
