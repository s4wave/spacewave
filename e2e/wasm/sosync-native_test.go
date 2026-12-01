//go:build !js

package wasm

import (
	"bufio"
	"os"
	"strings"
	"testing"
	"time"

	sosync "github.com/s4wave/spacewave/core/sobject/sync"
)

// Debug lines the shared object sync writes for each stream and transfer.
const (
	sosyncStartedLine = `msg="shared object synchronization started"`
	sosyncYieldedLine = `msg="shared object synchronization yielded to a transfer stream"`
	sosyncClosedLine  = `msg="shared object stream closed beside a transfer stream"`
	sosyncFetchLine   = `msg="fetching shared object state in pieces"`
)

// TestNativeSOSyncProtocols runs two native daemons on one Space over
// peer-to-peer sync and reads from their debug logs which protocol carried
// each change. With both daemons on the default protocols, the Space's state
// moves over the transfer protocol, each peer's sync stream yields to it, and
// a restarted daemon fetches the change it missed over it. With one daemon
// limited to the sync protocol, the pair still converges over the sync
// protocol alone. Each phase logs its per-daemon counts as evidence.
func TestNativeSOSyncProtocols(t *testing.T) {
	// Serve signaling on loopback for both daemons.
	endpoint, stop, err := startE2ECloudAuthConfigEndpoint("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	transfer, sync := "protocol="+string(sosync.TransferProtocolID), "protocol="+string(sosync.SyncProtocolID)

	// Both daemons on the default protocols converge to the transfer
	// protocol, and a restart resumes over it.
	t.Run("default", func(t *testing.T) {
		owner, joiner := startNativeSOSyncPair(t, endpoint)
		logSOSyncCounts(t, "owner", owner, 0)
		logSOSyncCounts(t, "joiner", joiner, 0)
		for _, d := range []*sceneNativeDevice{owner, joiner} {
			if n := logLines(t, d, 0, sosyncStartedLine, transfer); n == 0 {
				t.Fatalf("%s started no transfer stream", d.statePath)
			}
		}
		fetches, yields := 0, 0
		for _, d := range []*sceneNativeDevice{owner, joiner} {
			fetches += logLines(t, d, 0, sosyncFetchLine)
			yields += logLines(t, d, 0, sosyncYieldedLine) + logLines(t, d, 0, sosyncClosedLine)
		}
		if fetches == 0 {
			t.Fatal("neither daemon fetched state in pieces")
		}
		if yields == 0 {
			t.Fatal("no sync stream yielded to a transfer stream")
		}

		// Restart the joiner while the owner writes, and check it resumes
		// over the transfer protocol.
		joiner.stop()
		mark := logSize(t, joiner)
		owner.run("space", "object", "create", "--type", "fs", "second")
		joiner.start()
		waitNativeObject(t, joiner, "second")
		logSOSyncCounts(t, "restarted joiner", joiner, mark)
		if logLines(t, joiner, mark, sosyncStartedLine, transfer) == 0 || logLines(t, joiner, mark, sosyncFetchLine) == 0 {
			t.Fatal("the restarted joiner did not resume over the transfer protocol")
		}
	})

	// A joiner limited to the sync protocol converges with a default owner
	// over the sync protocol, and neither side starts a transfer stream.
	t.Run("sync-only-peer", func(t *testing.T) {
		owner, joiner := startNativeSOSyncPair(t, endpoint, sosync.ProtocolsEnv+"=2")
		logSOSyncCounts(t, "owner", owner, 0)
		logSOSyncCounts(t, "sync-only joiner", joiner, 0)
		for _, d := range []*sceneNativeDevice{owner, joiner} {
			if logLines(t, d, 0, sosyncStartedLine, sync) == 0 {
				t.Fatalf("%s started no sync stream", d.statePath)
			}
			if logLines(t, d, 0, sosyncStartedLine, transfer) != 0 {
				t.Fatalf("%s started a transfer stream with a sync-only peer", d.statePath)
			}
		}
	})
}

// startNativeSOSyncPair starts an owner daemon on the default protocols and a
// joiner daemon with joinerEnv, both logging at debug level. The owner creates
// a Space and an object, the joiner redeems the owner's invite, and the pair
// returns once the joiner lists the object.
func startNativeSOSyncPair(t *testing.T, endpoint string, joinerEnv ...string) (*sceneNativeDevice, *sceneNativeDevice) {
	// Start both daemons with a local account each.
	debug := "BLDR_LOG_LEVEL=debug"
	owner := startSceneNativeDevice(t, endpoint, debug)
	joiner := startSceneNativeDevice(t, endpoint, append([]string{debug}, joinerEnv...)...)
	owner.run("login", "local")
	joiner.run("login", "local")

	// Share a Space with one object, and wait for the joiner to see it.
	spaceID := strings.TrimSpace(owner.run("space", "create", "Sync"))
	owner.run("space", "object", "create", "--type", "fs", "first")
	joiner.redeem(strings.TrimSpace(owner.run("space", "invite", spaceID)))
	waitNativeObject(t, joiner, "first")
	return owner, joiner
}

// waitNativeObject lists the daemon's Space objects every second until key
// appears. The CLI has no watch for a peer's change.
func waitNativeObject(t *testing.T, d *sceneNativeDevice, key string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		out, err := d.command("space", "object", "list").CombinedOutput()
		if err == nil && strings.Contains(string(out), key) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("object %q never reached %s: %v\n%s", key, d.statePath, err, out)
		}
		time.Sleep(time.Second)
	}
}

// logSOSyncCounts logs how many streams of each protocol the daemon started
// past offset, and how many transfers, yields and closed streams it logged.
func logSOSyncCounts(t *testing.T, name string, d *sceneNativeDevice, offset int64) {
	t.Helper()
	t.Logf(
		"%s: %d transfer streams, %d sync streams, %d fetches in pieces, %d yielded, %d closed beside a transfer",
		name,
		logLines(t, d, offset, sosyncStartedLine, "protocol="+string(sosync.TransferProtocolID)),
		logLines(t, d, offset, sosyncStartedLine, "protocol="+string(sosync.SyncProtocolID)),
		logLines(t, d, offset, sosyncFetchLine),
		logLines(t, d, offset, sosyncYieldedLine),
		logLines(t, d, offset, sosyncClosedLine),
	)
}

// logSize returns the length of the daemon's log, as an offset for logLines.
func logSize(t *testing.T, d *sceneNativeDevice) int64 {
	t.Helper()
	info, err := os.Stat(d.log)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

// logLines counts the lines of the daemon's log past offset that contain
// every part.
func logLines(t *testing.T, d *sceneNativeDevice, offset int64, parts ...string) int {
	t.Helper()

	// Open the log at offset.
	f, err := os.Open(d.log)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Seek(offset, 0); err != nil {
		t.Fatal(err)
	}

	// Count the matching lines.
	n := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for scanner.Scan() {
		line := scanner.Text()
		matched := true
		for _, part := range parts {
			matched = matched && strings.Contains(line, part)
		}
		if matched {
			n++
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return n
}
