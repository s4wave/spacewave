//go:build !js

package wasm

import (
	"bufio"
	"strings"
	"testing"
)

// TestNativePairingRestart pairs two native daemons on one local account and
// checks that a Space's changes reach the other Device in both directions, and
// again after each daemon restarts.
func TestNativePairingRestart(t *testing.T) {
	// Give the first Device an account with a Space.
	endpoint, stop, err := startE2ECloudAuthConfigEndpoint("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	first, second := startSceneNativeDevice(t, endpoint), startSceneNativeDevice(t, endpoint)
	first.run("login", "local")
	first.run("space", "create", "Paired")
	first.run("space", "object", "create", "--type", "fs", "before-pairing")

	// Pair the second Device, which copies the Space.
	pairNativeDevices(t, first, second)
	waitNativeObject(t, second, "before-pairing")

	// Sync a change in each direction.
	first.run("space", "object", "create", "--type", "fs", "from-first")
	waitNativeObject(t, second, "from-first")
	second.run("space", "object", "create", "--type", "fs", "from-second")
	waitNativeObject(t, first, "from-second")

	// Restart each Device while the other writes. The restarted one catches up,
	// and then sends a change of its own.
	for _, restart := range []struct {
		// name begins the names of the objects created around the restart.
		name string
		// restarted is the Device that restarts.
		restarted *sceneNativeDevice
		// other keeps running.
		other *sceneNativeDevice
	}{
		{"second-restarts", second, first},
		{"first-restarts", first, second},
	} {
		restart.restarted.stop()
		restart.other.run("space", "object", "create", "--type", "fs", restart.name+"-missed")
		restart.restarted.start()
		waitNativeObject(t, restart.restarted, restart.name+"-missed")
		restart.restarted.run("space", "object", "create", "--type", "fs", restart.name+"-after")
		waitNativeObject(t, restart.other, restart.name+"-after")
	}
}

// pairNativeDevices adds the account of offer's Session to join.
func pairNativeDevices(t *testing.T, offer, join *sceneNativeDevice) {
	// Issue a code and read it from the first line.
	t.Helper()
	pair := offer.command("session", "pair", "--yes")
	out, err := pair.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := pair.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(out)
	line, err := lines.ReadString('\n')
	code, ok := strings.CutPrefix(strings.TrimSpace(line), "Pairing code: ")
	if err != nil || !ok {
		t.Fatalf("session pair printed %q: %v\n%s", line, err, offer.tail())
	}

	// Enter it on the other Device, and wait until both approved.
	join.run("login", "pair", "--code", code)
	if _, err := lines.WriteTo(t.Output()); err != nil {
		t.Fatal(err)
	}
	if err := pair.Wait(); err != nil {
		t.Fatalf("session pair: %v\n%s", err, offer.tail())
	}
}
