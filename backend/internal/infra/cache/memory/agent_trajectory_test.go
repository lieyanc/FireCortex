package memory

import (
	"context"
	"testing"
	"time"

	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
)

func TestAgentTrajectoryBusPublishSubscribeAndIsolation(t *testing.T) {
	bus := NewAgentTrajectoryBus()
	ctx := context.Background()

	subA, err := bus.SubscribeTrajectoryEvents(ctx, "run-a")
	if err != nil {
		t.Fatalf("subscribe run-a: %v", err)
	}
	defer subA.Close()

	subB, err := bus.SubscribeTrajectoryEvents(ctx, "run-b")
	if err != nil {
		t.Fatalf("subscribe run-b: %v", err)
	}
	defer subB.Close()

	want := domainagent.TrajectoryEvent{
		RunID:       "run-a",
		Seq:         1,
		EventType:   domainagent.EventTypePlan,
		PayloadJSON: `{"step":1}`,
		CreatedAt:   time.Now().UTC(),
	}
	if err := bus.PublishTrajectoryEvent(ctx, want); err != nil {
		t.Fatalf("publish: %v", err)
	}

	select {
	case got := <-subA.Events():
		if got.RunID != want.RunID || got.Seq != want.Seq || got.EventType != want.EventType {
			t.Fatalf("unexpected event: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for event on run-a")
	}

	select {
	case leaked := <-subB.Events():
		t.Fatalf("run-b received event belonging to run-a: %+v", leaked)
	case <-time.After(50 * time.Millisecond):
	}

	if err := subA.Close(); err != nil {
		t.Fatalf("close subA: %v", err)
	}
	// Publishing after close must not panic.
	if err := bus.PublishTrajectoryEvent(ctx, want); err != nil {
		t.Fatalf("publish after close: %v", err)
	}
}
