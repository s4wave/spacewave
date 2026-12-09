package sandbox_s4fsns

import (
	"archive/tar"
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_container "github.com/s4wave/spacewave/os/container"
)

// TestStopRetainsInstanceOnCleanupFailure proves that when unmount cleanup
// fails, Stop keeps the runtime tracked in r.instances and returns
// RuntimeStopped=false on every retry instead of falsely confirming stop.
func TestStopRetainsInstanceOnCleanupFailure(t *testing.T) {
	// Build a minimal tar root cursor and inject an execFn whose cleanup fails.
	ctx := t.Context()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: time.Unix(1700000000, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	cur, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}

	rt := NewRuntime(t.TempDir(), nil)
	rt.execFn = func(
		runCtx context.Context,
		_ *os_container.ContainerSpec,
		_ unixfs.FSCursor,
		_ unixfs.FSCursor,
		_ string,
	) (*os_container.ExecResult, error) {
		<-runCtx.Done()
		return &os_container.ExecResult{
			ExitCode: -1,
			Cleanup: os_container.ExecCleanup{
				RuntimeStopped: true,
				UnmountedRoot:  false,
				Error:          "unmount root: device or resource busy",
			},
		}, runCtx.Err()
	}

	// Start the sandbox instance.
	const id = "s4fs-cleanup-fail"
	_, err = rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:  id,
		RootCursor: cur,
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/sleep", "30"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
		},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// First Stop must fail closed with RuntimeStopped=false and retain id.
	receipt1, err1 := rt.Stop(ctx, id)
	if err1 == nil || receipt1.GetRuntimeStopped() {
		t.Fatalf("first Stop = (%+v, %v), want RuntimeStopped=false and error", receipt1, err1)
	}
	rt.mtx.Lock()
	_, stillTracked := rt.instances[id]
	rt.mtx.Unlock()
	if !stillTracked {
		t.Fatal("instance was deleted from r.instances despite cleanup error")
	}

	// A second Stop retry must STILL fail closed rather than falsely reporting stopped.
	receipt2, err2 := rt.Stop(ctx, id)
	if err2 == nil || receipt2.GetRuntimeStopped() {
		t.Fatalf("second Stop = (%+v, %v), want RuntimeStopped=false and error", receipt2, err2)
	}
}
