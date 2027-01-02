package signaling

import (
	"testing"

	"github.com/aperturerobotics/controllerbus/core"
	"github.com/sirupsen/logrus"
)

// TestExSignalPeerIdle checks that a lookup no controller answers returns no
// session.
func TestExSignalPeerIdle(t *testing.T) {
	// Look up a session on a bus without signaling.
	b, _, err := core.NewCoreBus(t.Context(), logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	sess, rel, err := ExSignalPeer(t.Context(), b, "test", "local", "remote", true)
	if err != nil {
		t.Fatal(err)
	}
	if sess != nil || rel != nil {
		t.Fatal("an idle lookup returned a session")
	}
}
