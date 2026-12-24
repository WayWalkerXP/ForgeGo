package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// ScheduledTask configures one periodic background job.
type ScheduledTask struct {
	Name           string
	Interval       time.Duration
	RunImmediately bool
	Fn             func(ctx context.Context) error
}

// Scheduler runs registered periodic tasks without overlapping executions of the
// same task and exits cleanly when stopped or when its context is cancelled.
type Scheduler struct {
	logger *slog.Logger

	mu      sync.Mutex
	tasks   []ScheduledTask
	started bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// NewScheduler constructs a periodic task scheduler.
func NewScheduler(logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{logger: logger}
}

// Register adds a periodic task before Start is called.
func (s *Scheduler) Register(task ScheduledTask) error {
	if task.Name == "" {
		return fmt.Errorf("scheduled task name is required")
	}
	if task.Interval <= 0 {
		return fmt.Errorf("scheduled task %q interval must be positive", task.Name)
	}
	if task.Fn == nil {
		return fmt.Errorf("scheduled task %q function is required", task.Name)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return fmt.Errorf("cannot register task %q after scheduler has started", task.Name)
	}
	s.tasks = append(s.tasks, task)
	return nil
}

// Start launches background loops for all registered tasks under ctx.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	tasks := append([]ScheduledTask(nil), s.tasks...)
	s.mu.Unlock()

	for _, task := range tasks {
		s.wg.Add(1)
		go s.runLoop(runCtx, task)
	}
}

// Stop cancels all scheduled loops and waits for them to terminate cleanly.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

func (s *Scheduler) runLoop(ctx context.Context, task ScheduledTask) {
	defer s.wg.Done()

	execOnce := func() {
		if err := task.Fn(ctx); err != nil && ctx.Err() == nil {
			s.logger.Error("scheduled task failed", "task", task.Name, "err", err)
		}
	}

	if task.RunImmediately {
		execOnce()
	}

	ticker := time.NewTicker(task.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			execOnce()
		}
	}
}
