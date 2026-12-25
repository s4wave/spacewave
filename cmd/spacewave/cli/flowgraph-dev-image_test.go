//go:build !js

package spacewave_cli

import (
	"testing"

	"github.com/s4wave/spacewave/net/peer"
)

// TestFlowgraphDevImagePublication checks that the command publishes the pinned
// image, and that it refuses to run without a release or a tools object.
func TestFlowgraphDevImagePublication(t *testing.T) {
	// Describe an image from the command's arguments.
	pub, err := (&flowgraphDevImageArgs{tools: "fs/tools"}).publication("os/dev")
	if err != nil {
		t.Fatal(err)
	}
	if pub.ReleaseKey != "os/dev" || pub.ToolsKey != "fs/tools" || len(pub.Lock.GetArtifacts()) == 0 {
		t.Errorf("publication = %s from %s with %d downloads", pub.ReleaseKey, pub.ToolsKey, len(pub.Lock.GetArtifacts()))
	}

	// Refuse half a description.
	if _, err := (&flowgraphDevImageArgs{tools: "fs/tools"}).publication(""); err == nil {
		t.Error("accepted an empty release key")
	}
	if _, err := (&flowgraphDevImageArgs{}).publication("os/dev"); err == nil {
		t.Error("accepted an empty tools key")
	}
}

// TestRunPlacement checks which peer a run's Worker placement names.
func TestRunPlacement(t *testing.T) {
	// Leave the choice of Worker to the Cluster.
	sender := peer.ID("session")
	if placement := runPlacement("", "device", sender); placement != nil {
		t.Errorf("placement = %v without a Worker", placement)
	}

	// Default to the session, unless the caller names a Device.
	if got := runPlacement("worker/a", "", sender).GetPeerId(); got != sender.String() {
		t.Errorf("peer = %s, want the session", got)
	}
	if got := runPlacement("worker/a", "device", sender).GetPeerId(); got != "device" {
		t.Errorf("peer = %s, want the Device", got)
	}
}
