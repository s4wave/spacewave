package sandbox_bwrap_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
)

// TestStartKeepsRunningInstance starts a second process under the runtime ID of
// a running one, and requires a Stop to end the first. A script takes the place
// of bwrap.
func TestStartKeepsRunningInstance(t *testing.T) {
	// Write a script that ignores the bwrap arguments and sleeps.
	if runtime.GOOS != "linux" {
		t.Skip("bwrap execution requires Linux")
	}
	fake := filepath.Join(t.TempDir(), "bwrap")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil { //nolint:gosec // the test runs it
		t.Fatal(err)
	}
	ctx := t.Context()
	rt := sandbox_bwrap.NewRuntime(fake, nil)
	req := &forge_sandbox.StartRequest{
		RuntimeID: "relaunch",
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			NetworkMode:        forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			Entrypoint:         []string{"/bin/true"},
			MilliCpu:           250,
			MemoryBytes:        64 << 20,
			StopTimeoutSeconds: 5,
		},
	}
	first, err := rt.Start(ctx, req)
	if err != nil {
		t.Fatal(err)
	}

	// Refuse the second launch while the first runs.
	if _, err := rt.Start(ctx, req); err == nil {
		t.Error("a second process started under the ID of a running one")
	}

	// Stop the ID and require the first process to be gone.
	if _, err := rt.Stop(ctx, req.RuntimeID); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_, _, _ = first.Wait(ctx)
	}()
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the first process still runs after the stop")
	}

	// The ID is free again after the stop.
	if _, err := rt.Start(ctx, req); err != nil {
		t.Fatalf("start after the stop: %v", err)
	}
	if _, err := rt.Stop(ctx, req.RuntimeID); err != nil {
		t.Fatal(err)
	}
}
