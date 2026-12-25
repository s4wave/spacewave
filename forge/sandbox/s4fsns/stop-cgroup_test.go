package sandbox_s4fsns

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_container "github.com/s4wave/spacewave/os/container"
)

// TestStopRetriesCgroupRemoval verifies a Stop that could not remove the
// sandbox's cgroup keeps the instance, and that the next Stop tries the removal
// again and confirms the stop once it succeeds, with the writes the run lost.
func TestStopRetriesCgroupRemoval(t *testing.T) {
	// Build a minimal root.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	root, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}

	// Run a container whose cgroup is busy at its teardown and at one retry.
	busy := errors.New("device or resource busy")
	removals := 0
	rt := NewRuntime(t.TempDir(), nil)
	rt.hostCheck = nil
	rt.execFn = func(ctx context.Context, _ *os_container.ContainerSpec, _, _ unixfs.FSCursor, _ string) (*os_container.ExecResult, error) {
		<-ctx.Done()
		return &os_container.ExecResult{Cleanup: os_container.ExecCleanup{
			RuntimeStopped: true,
			UnmountedRoot:  true,
			LostWrites:     "/work: input/output error",
			RemoveCgroup: func() error {
				removals++
				if removals == 1 {
					return busy
				}
				return nil
			},
		}}, ctx.Err()
	}

	// Start it.
	const id = "s4fs-busy-cgroup"
	if _, err := rt.Start(t.Context(), &forge_sandbox.StartRequest{
		RuntimeID:  id,
		RootCursor: root,
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/sleep", "30"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Refuse to confirm the stop while the cgroup remains.
	receipt, err := rt.Stop(t.Context(), id)
	if err == nil || !strings.Contains(err.Error(), "remove cgroup: "+busy.Error()) || receipt.GetRuntimeStopped() {
		t.Fatalf("first Stop = (%+v, %v), want a cgroup removal error", receipt, err)
	}

	// Confirm it once the removal succeeds, and tell what was lost.
	receipt, err = rt.Stop(t.Context(), id)
	if err != nil || !receipt.GetRuntimeStopped() || receipt.GetLostWrites() != "/work: input/output error" {
		t.Fatalf("second Stop = (%+v, %v), want stopped with lost writes", receipt, err)
	}
	rt.mtx.Lock()
	_, tracked := rt.instances[id]
	rt.mtx.Unlock()
	if tracked || removals != 2 {
		t.Fatalf("tracked = %v after %d removals, want untracked after 2", tracked, removals)
	}
}
