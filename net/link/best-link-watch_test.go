//go:build !tinygo

package link

import (
	"testing"

	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/sirupsen/logrus"
)

// TestBestLinkWatchEndStopsNotifications ends one of two watches of a peer and
// then ends the demand they shared.
func TestBestLinkWatchEndStopsNotifications(t *testing.T) {
	// Watch one peer twice, so the directive outlives the first watch.
	b, _, err := cbc.NewCoreBus(t.Context(), logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	ended, endWatch, ref, err := newBestLinkWatch(t.Context(), b, "local", "remote")
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	held, endHeld, heldRef, err := newBestLinkWatch(t.Context(), b, "local", "remote")
	if err != nil {
		t.Fatal(err)
	}
	defer heldRef.Release()
	defer endHeld()

	// Close the directive after the first watch has ended.
	endWatch()
	for _, di := range b.GetDirectives() {
		if _, ok := di.GetDirective().(EstablishLinkWithPeer); ok {
			di.Close()
		}
	}

	// Only the held watch learns that the demand ended.
	if _, err := held.wait(t.Context(), nil); err != ErrNoMountedLink {
		t.Fatalf("held watch error = %v, want %v", err, ErrNoMountedLink)
	}
	if ended.err != nil {
		t.Fatalf("ended watch was notified: %v", ended.err)
	}
}
