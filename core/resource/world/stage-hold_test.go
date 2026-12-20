package resource_world

import "testing"

// TestStageHoldDefersReleaseUntilClose checks that a stage released through a
// hold stays open until the owner closes the hold, a release after Close is
// immediate, each release runs once, and a nil hold releases at once.
func TestStageHoldDefersReleaseUntilClose(t *testing.T) {
	hold := NewStageHold()
	var early, late int
	release := hold.deferRelease(func() { early++ })

	// The caller's release, and a repeat of it, keep the stage open.
	release()
	release()
	if early != 0 {
		t.Fatalf("stage released before Close: %d", early)
	}

	// Close releases it once, and a second Close releases nothing more.
	hold.Close()
	hold.Close()
	if early != 1 {
		t.Fatalf("Close released the stage %d times, want 1", early)
	}

	// A release after Close happens at once.
	hold.deferRelease(func() { late++ })()
	if late != 1 {
		t.Fatalf("release after Close ran %d times, want 1", late)
	}

	// A mount without a hold releases at once.
	var direct int
	(*StageHold)(nil).deferRelease(func() { direct++ })()
	if direct != 1 {
		t.Fatalf("nil hold deferred the release")
	}
}
