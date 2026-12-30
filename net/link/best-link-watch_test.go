//go:build !tinygo

package link

import (
	"testing"

	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/sirupsen/logrus"
)

// TestBestLinkWatchReleaseEndsNotifications releases one of two watches of a
// peer and then ends the demand they shared.
func TestBestLinkWatchReleaseEndsNotifications(t *testing.T) {
	// Watch one peer twice, so the directive outlives the first watch.
	b, _, err := cbc.NewCoreBus(t.Context(), logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	released, release, err := newBestLinkWatch(t.Context(), b, "local", "remote")
	if err != nil {
		t.Fatal(err)
	}
	held, releaseHeld, err := newBestLinkWatch(t.Context(), b, "local", "remote")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseHeld()

	// Close the directive after the first watch has released it.
	release()
	for _, di := range b.GetDirectives() {
		if _, ok := di.GetDirective().(EstablishLinkWithPeer); ok {
			di.Close()
		}
	}

	// Only the held watch learns that the demand ended.
	if _, err := held.wait(t.Context(), nil); err != ErrNoMountedLink {
		t.Fatalf("held watch error = %v, want %v", err, ErrNoMountedLink)
	}
	if released.err != nil {
		t.Fatalf("released watch was notified: %v", released.err)
	}
}
