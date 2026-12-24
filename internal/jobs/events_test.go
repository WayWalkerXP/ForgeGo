package jobs_test

import (
	"testing"

	"github.com/waywalkerxp/forgego/internal/jobs"
)

func TestEventBus_PubSubAndSlowConsumerNonBlocking(t *testing.T) {
	t.Parallel()

	bus := jobs.NewEventBus()
	defer bus.Close()

	fastCh, unsubFast := bus.Subscribe(8)
	defer unsubFast()

	slowCh, unsubSlow := bus.Subscribe(1)
	defer unsubSlow()

	if bus.SubscriberCount() != 2 {
		t.Fatalf("SubscriberCount = %d, want 2", bus.SubscriberCount())
	}

	// Publish 3 events; slowCh (buf=1) must not block Publish.
	for i := range 3 {
		bus.Publish(jobs.Event{
			Type:  jobs.EventJobProgress,
			JobID: int64(i + 1),
		})
	}

	var gotIDs []int64
	for range 3 {
		evt := <-fastCh
		gotIDs = append(gotIDs, evt.ID)
	}
	if len(gotIDs) != 3 || !(gotIDs[0] < gotIDs[1] && gotIDs[1] < gotIDs[2]) {
		t.Fatalf("expected strictly monotonic event IDs, got %v", gotIDs)
	}

	// Slow consumer still receives its buffered first event cleanly.
	first := <-slowCh
	if first.JobID != 1 {
		t.Errorf("slowCh first JobID = %d, want 1", first.JobID)
	}

	unsubSlow()
	if bus.SubscriberCount() != 1 {
		t.Fatalf("SubscriberCount after unsub = %d, want 1", bus.SubscriberCount())
	}
}
