package world_block

import "testing"

// TestJoinReleasesRunsNextWhenFirstPanics checks that the second hold is
// released even when the first release panics, and that the panic still
// reaches the caller.
func TestJoinReleasesRunsNextWhenFirstPanics(t *testing.T) {
	// Join a first release that panics with a second that records its run.
	var order []string
	joined := joinReleases(
		func() {
			order = append(order, "first")
			panic("first release failed")
		},
		func() { order = append(order, "next") },
	)

	// Run the joined release and recover its panic.
	var got any
	func() {
		defer func() { got = recover() }()
		joined()
	}()

	// Check both ran in order and the panic propagated.
	if got != "first release failed" {
		t.Fatalf("panic = %v, want the first release's panic", got)
	}
	if len(order) != 2 || order[0] != "first" || order[1] != "next" {
		t.Fatalf("releases ran %v, want [first next]", order)
	}
}

// TestJoinReleasesNilSides checks that a nil side returns the other release.
func TestJoinReleasesNilSides(t *testing.T) {
	// Join each side with nil and run the result.
	ran := 0
	release := func() { ran++ }
	if joinReleases(nil, nil) != nil {
		t.Fatal("two nil releases joined to a release")
	}
	joinReleases(release, nil)()
	joinReleases(nil, release)()
	if ran != 2 {
		t.Fatalf("ran %d releases, want 2", ran)
	}
}
