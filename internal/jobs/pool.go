package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/store"
)

// ErrRunnerClosed is returned when submitting a job after the Runner has shut down.
var ErrRunnerClosed = errors.New("job runner is closed")

// Lane identifies which concurrency semaphore governs a job.
type Lane string

const (
	LaneFFmpeg Lane = "ffmpeg"
	LaneIO     Lane = "io"
	LaneAI     Lane = "ai"
)

// ProgressReporter updates persisted job progress and emits an EventJobProgress.
type ProgressReporter func(percent float64)

// ItemProgress describes live progress for the individual book/item currently
// being processed inside a batch job (resets 0 -> 100 per book).
type ItemProgress struct {
	BookIndex int     `json:"book_index"`
	BookTotal int     `json:"book_total"`
	ForgeID   string  `json:"forge_id,omitempty"`
	BookTitle string  `json:"book_title,omitempty"`
	Percent   float64 `json:"percent"`
}

type itemReporterKey struct{}

// ReportItemProgress records live current-book progress for the job associated with ctx.
func ReportItemProgress(ctx context.Context, item ItemProgress) {
	if fn, ok := ctx.Value(itemReporterKey{}).(func(ItemProgress)); ok && fn != nil {
		fn(item)
	}
}

// TaskFunc executes the body of a managed job.
type TaskFunc func(ctx context.Context, report ProgressReporter) error

// SubmitRequest describes a job to enqueue and execute on the Runner.
type SubmitRequest struct {
	ForgeID string
	Type    store.JobType
	Lane    Lane // Optional; defaults based on Type when empty.
	Fn      TaskFunc
}

// JobOutcome is delivered on the completion channel returned by Submit.
type JobOutcome struct {
	JobID  int64
	Status store.JobStatus
	Err    error
}

// Runner executes jobs with separate bounded semaphores for CPU-heavy ffmpeg
// conversions, filesystem I/O, and external/local AI calls.
type Runner struct {
	store  *store.Store
	bus    *EventBus
	logger *slog.Logger

	sems map[Lane]chan struct{}

	baseCtx    context.Context
	baseCancel context.CancelFunc

	mu           sync.Mutex
	closed       bool
	active       map[int64]context.CancelFunc
	itemProgress map[int64]ItemProgress
	wg           sync.WaitGroup
}

// NewRunner constructs a bounded multi-semaphore job runner.
func NewRunner(cfg config.ConcurrencyConfig, st *store.Store, bus *EventBus, logger *slog.Logger) *Runner {
	if logger == nil {
		logger = slog.Default()
	}
	if bus == nil {
		bus = NewEventBus()
	}

	ffmpegLimit := max(1, cfg.FFmpegWorkers)
	ioLimit := max(1, cfg.IOWorkers)
	aiLimit := max(1, cfg.AIWorkers)

	ctx, cancel := context.WithCancel(context.Background())
	return &Runner{
		store:  st,
		bus:    bus,
		logger: logger,
		sems: map[Lane]chan struct{}{
			LaneFFmpeg: make(chan struct{}, ffmpegLimit),
			LaneIO:     make(chan struct{}, ioLimit),
			LaneAI:     make(chan struct{}, aiLimit),
		},
		baseCtx:      ctx,
		baseCancel:   cancel,
		active:       make(map[int64]context.CancelFunc),
		itemProgress: make(map[int64]ItemProgress),
	}
}

// ItemProgress returns the latest live current-book progress for an active job.
func (r *Runner) ItemProgress(jobID int64) (ItemProgress, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.itemProgress[jobID]
	return item, ok
}

// LaneForJobType returns the default concurrency lane for a given JobType.
func LaneForJobType(t store.JobType) Lane {
	switch t {
	case store.JobTypeConvert:
		return LaneFFmpeg
	case store.JobTypeAIClean:
		return LaneAI
	default:
		return LaneIO
	}
}

// Bus returns the EventBus used by the runner.
func (r *Runner) Bus() *EventBus {
	return r.bus
}

// Submit persists a queued job in SQLite, publishes EventJobQueued, and schedules
// execution under the appropriate lane semaphore.
func (r *Runner) Submit(ctx context.Context, req SubmitRequest) (store.Job, <-chan JobOutcome, error) {
	if req.Fn == nil {
		return store.Job{}, nil, fmt.Errorf("%w: job task function is required", store.ErrInvalidInput)
	}
	if !req.Type.Valid() {
		return store.Job{}, nil, fmt.Errorf("%w: invalid job type %q", store.ErrInvalidInput, req.Type)
	}
	lane := req.Lane
	if lane == "" {
		lane = LaneForJobType(req.Type)
	}
	sem, ok := r.sems[lane]
	if !ok {
		return store.Job{}, nil, fmt.Errorf("%w: unknown job lane %q", store.ErrInvalidInput, lane)
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return store.Job{}, nil, ErrRunnerClosed
	}

	var forgeIDPtr *string
	if req.ForgeID != "" {
		id := req.ForgeID
		forgeIDPtr = &id
	}
	created, err := r.store.CreateJob(ctx, store.Job{
		ForgeID: forgeIDPtr,
		Type:    req.Type,
		Status:  store.JobStatusQueued,
	})
	if err != nil {
		r.mu.Unlock()
		return store.Job{}, nil, err
	}

	jobCtx, jobCancel := context.WithCancel(r.baseCtx)
	r.active[created.ID] = jobCancel
	r.wg.Add(1)
	r.mu.Unlock()

	r.bus.Publish(Event{
		Type:    EventJobQueued,
		ForgeID: req.ForgeID,
		JobID:   created.ID,
		Payload: map[string]any{
			"type": created.Type,
			"lane": lane,
		},
	})

	done := make(chan JobOutcome, 1)
	go r.execute(jobCtx, jobCancel, created, req.ForgeID, lane, sem, req.Fn, done)
	return created, done, nil
}

// Cancel cancels a queued or running job by ID. Returns true if the job was active.
func (r *Runner) Cancel(jobID int64) bool {
	r.mu.Lock()
	cancel, ok := r.active[jobID]
	r.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

// Shutdown cancels remaining work and waits for all worker goroutines to exit,
// or returns ctx.Err() if the caller's deadline expires first.
func (r *Runner) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()

	r.baseCancel()

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Wait drains all currently submitted jobs without cancelling them.
func (r *Runner) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runner) execute(
	jobCtx context.Context,
	jobCancel context.CancelFunc,
	job store.Job,
	forgeID string,
	lane Lane,
	sem chan struct{},
	fn TaskFunc,
	done chan<- JobOutcome,
) {
	defer r.wg.Done()
	defer close(done)
	defer func() {
		jobCancel()
		r.mu.Lock()
		delete(r.active, job.ID)
		delete(r.itemProgress, job.ID)
		r.mu.Unlock()
	}()

	// Wait for semaphore slot or cancellation.
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-jobCtx.Done():
		r.finishJob(job.ID, forgeID, store.JobStatusCancelled, 0, jobCtx.Err(), done)
		return
	}

	// Double-check cancellation right after acquiring semaphore.
	if err := jobCtx.Err(); err != nil {
		r.finishJob(job.ID, forgeID, store.JobStatusCancelled, 0, err, done)
		return
	}

	// Mark running in SQLite using a non-cancelled write context.
	writeCtx := context.WithoutCancel(jobCtx)
	if err := r.store.UpdateJobStatus(writeCtx, job.ID, store.JobStatusRunning, 0, nil); err != nil {
		r.logger.Error("updating job to running failed", "job_id", job.ID, "err", err)
	}
	r.bus.Publish(Event{
		Type:    EventJobStarted,
		ForgeID: forgeID,
		JobID:   job.ID,
		Payload: map[string]any{"type": job.Type, "lane": lane},
	})

	var (
		progressMu  sync.Mutex
		lastPercent float64
	)
	report := func(pct float64) {
		clamped := min(100.0, max(0.0, pct))
		progressMu.Lock()
		if clamped < lastPercent {
			clamped = lastPercent
		}
		lastPercent = clamped
		progressMu.Unlock()

		_ = r.store.UpdateJobStatus(writeCtx, job.ID, store.JobStatusRunning, clamped, nil)
		r.bus.Publish(Event{
			Type:    EventJobProgress,
			ForgeID: forgeID,
			JobID:   job.ID,
			Payload: map[string]any{"progress_pct": clamped},
		})
	}

	taskCtx := context.WithValue(jobCtx, itemReporterKey{}, func(item ItemProgress) {
		item.Percent = min(100.0, max(0.0, item.Percent))
		r.mu.Lock()
		r.itemProgress[job.ID] = item
		r.mu.Unlock()
		r.bus.Publish(Event{
			Type:    EventJobProgress,
			ForgeID: item.ForgeID,
			JobID:   job.ID,
			Payload: map[string]any{"item_progress": item},
		})
	})

	runErr := safeCallTask(taskCtx, fn, report)

	progressMu.Lock()
	finalPct := lastPercent
	progressMu.Unlock()

	switch {
	case runErr == nil:
		r.finishJob(job.ID, forgeID, store.JobStatusDone, 100.0, nil, done)
	case errors.Is(runErr, context.Canceled) || errors.Is(jobCtx.Err(), context.Canceled):
		r.finishJob(job.ID, forgeID, store.JobStatusCancelled, finalPct, runErr, done)
	default:
		r.finishJob(job.ID, forgeID, store.JobStatusFailed, finalPct, runErr, done)
	}
}

func (r *Runner) finishJob(jobID int64, forgeID string, status store.JobStatus, pct float64, runErr error, done chan<- JobOutcome) {
	var errMsg *string
	if runErr != nil {
		s := runErr.Error()
		errMsg = &s
	}

	// Persist terminal state even if the job context was cancelled.
	if err := r.store.UpdateJobStatus(context.Background(), jobID, status, pct, errMsg); err != nil {
		r.logger.Error("updating terminal job status failed", "job_id", jobID, "status", status, "err", err)
	}

	evtType := EventJobCompleted
	switch status {
	case store.JobStatusFailed:
		evtType = EventJobFailed
	case store.JobStatusCancelled:
		evtType = EventJobCancelled
	}

	payload := map[string]any{
		"status":       status,
		"progress_pct": pct,
	}
	if errMsg != nil {
		payload["error"] = *errMsg
	}
	r.bus.Publish(Event{
		Type:    evtType,
		ForgeID: forgeID,
		JobID:   jobID,
		Payload: payload,
	})

	done <- JobOutcome{
		JobID:  jobID,
		Status: status,
		Err:    runErr,
	}
}

func safeCallTask(ctx context.Context, fn TaskFunc, report ProgressReporter) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("job panicked: %v", rec)
		}
	}()
	return fn(ctx, report)
}
