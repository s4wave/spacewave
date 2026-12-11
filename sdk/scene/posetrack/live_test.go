package s4wave_posetrack

import (
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
)

// TestLiveFollow applies poses read from a source, skips stale captures, and
// stops cleanly when the source closes.
func TestLiveFollow(t *testing.T) {
	// Follow a source in the background, reporting each applied batch.
	live := NewLive()
	source := NewSource(KeyframeInterval)
	changes := make(chan []*Pose, 4)
	done := make(chan error, 1)
	go func() {
		done <- live.Follow(t.Context(), source, func(p []*Pose) { changes <- p })
	}()

	// Apply a published pose and report it.
	source.Publish(testPose("a", 1))
	applied := <-changes
	if len(applied) != 1 || live.Pose("a").GetTransform().GetPosition().GetX() != 1 {
		t.Fatalf("applied %v, held %v", applied, live.Pose("a"))
	}

	// Keep the newer pose when an older capture arrives.
	stale := testPose("a", 9)
	stale.CapturedAt = timestamp.New(time.Now().Add(-time.Hour))
	if got := live.Apply(stale); len(got) != 0 || live.Pose("a").GetTransform().GetPosition().GetX() != 1 {
		t.Fatalf("stale pose applied: %v", got)
	}

	// End the follow loop without error when the source closes.
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("follow: %v", err)
	}
}
