// Package jobs provides forge's bounded multi-semaphore worker pool, internal
// periodic scheduler, and SSE-ready pub/sub event bus.
package jobs

import (
	"sync"
	"sync/atomic"
	"time"
)

// EventType classifies domain and job lifecycle events published on the EventBus.
type EventType string

const (
	EventJobQueued         EventType = "job.queued"
	EventJobStarted        EventType = "job.started"
	EventJobProgress       EventType = "job.progress"
	EventJobCompleted      EventType = "job.completed"
	EventJobFailed         EventType = "job.failed"
	EventJobCancelled      EventType = "job.cancelled"
	EventBookUpdated       EventType = "book.updated"
	EventProposalCreated   EventType = "proposal.created"
	EventProposalResolved  EventType = "proposal.resolved"
	EventOperationRecorded EventType = "operation.recorded"
	EventOperationReverted EventType = "operation.reverted"
)

// Event is an immutable event value fanned out to SSE and TUI subscribers.
type Event struct {
	ID        int64     `json:"id"`
	Type      EventType `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	ForgeID   string    `json:"forge_id,omitempty"`
	JobID     int64     `json:"job_id,omitempty"`
	Payload   any       `json:"payload,omitempty"`
}

// EventBus fans out events to zero or more concurrent subscribers without
// blocking publishers.
type EventBus struct {
	mu      sync.RWMutex
	closed  bool
	nextSub uint64
	subs    map[uint64]chan Event
	seq     atomic.Int64
}

// NewEventBus constructs an empty EventBus ready for publishing and subscribing.
func NewEventBus() *EventBus {
	return &EventBus{
		subs: make(map[uint64]chan Event),
	}
}

// Subscribe registers a subscriber channel and returns the receive-only channel
// alongside an idempotent unsubscribe function.
func (b *EventBus) Subscribe(bufferSize int) (<-chan Event, func()) {
	if bufferSize <= 0 {
		bufferSize = 64
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		ch := make(chan Event)
		close(ch)
		return ch, func() {}
	}
	b.nextSub++
	id := b.nextSub
	ch := make(chan Event, bufferSize)
	b.subs[id] = ch
	b.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			if sub, ok := b.subs[id]; ok {
				delete(b.subs, id)
				close(sub)
			}
			b.mu.Unlock()
		})
	}
	return ch, unsubscribe
}

// Publish stamps a monotonic ID and UTC timestamp (if unset) and delivers evt
// non-blockingly to every active subscriber.
func (b *EventBus) Publish(evt Event) Event {
	evt.ID = b.seq.Add(1)
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now().UTC()
	}

	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return evt
	}

	for _, ch := range b.subs {
		select {
		case ch <- evt:
		default:
			// Drop for slow consumers rather than stalling worker goroutines.
		}
	}
	return evt
}

// SubscriberCount reports the number of active subscribers.
func (b *EventBus) SubscriberCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}

// Close closes all active subscriber channels and prevents future subscriptions.
func (b *EventBus) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for id, ch := range b.subs {
		delete(b.subs, id)
		close(ch)
	}
}
