package sandbox_s4fsns

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_container "github.com/s4wave/spacewave/os/container"
)

// newEmptyTarCursor returns a cursor over a tar holding one directory.
func newEmptyTarCursor(t *testing.T) unixfs.FSCursor {
	t.Helper()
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
	return cur
}

// TestS4fsNsRunDirAndUnixfsMounts verifies Start serves UnixFS mounts from
// MountCursors, binds the runtime-owned run directory at GuestBridgeRunDir,
// dials the GuestBridge socket there, and removes the directory on Stop.
func TestS4fsNsRunDirAndUnixfsMounts(t *testing.T) {
	// Start with a fake namespace runner that records the container spec.
	ctx := t.Context()
	base := t.TempDir()
	rt := NewRuntime(base, nil)
	rt.hostCheck = nil
	specCh := make(chan *os_container.ContainerSpec, 1)
	rt.execFn = func(
		runCtx context.Context,
		spec *os_container.ContainerSpec,
		_ unixfs.FSCursor,
		_ unixfs.FSCursor,
		_ string,
	) (*os_container.ExecResult, error) {
		specCh <- spec
		<-runCtx.Done()
		return &os_container.ExecResult{
			Cleanup: os_container.ExecCleanup{RuntimeStopped: true, UnmountedRoot: true},
		}, nil
	}
	mountCursor := newEmptyTarCursor(t)
	sandboxSpec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		Entrypoint:     []string{"/usr/bin/spacewave-guestbridge"},
		MilliCpu:       250,
		MemoryBytes:    64 << 20,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/docs", Target: "/data"},
		},
		Backend: &forge_sandbox.SandboxSpec_S4FsNs{S4FsNs: &forge_sandbox.S4FsNsBackendConfig{}},
	}
	const id = "s4fs-mounts-1"
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:    id,
		RootCursor:   newEmptyTarCursor(t),
		MountCursors: map[string]unixfs.FSCursor{"/data": mountCursor},
		Spec:         sandboxSpec,
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// The UnixFS mount carries its cursor and the run directory is bound last.
	spec := <-specCh
	if len(spec.Mounts) != 2 {
		t.Fatalf("mounts = %+v, want the UnixFS mount and the run directory", spec.Mounts)
	}
	if spec.Mounts[0].Target != "/data" || spec.Mounts[0].Cursor != mountCursor {
		t.Fatalf("unixfs mount = %+v, want /data with its cursor", spec.Mounts[0])
	}

	// The run directory is this run's own and private.
	runDir := spec.Mounts[1].Source
	if filepath.Dir(runDir) != base || !strings.HasPrefix(filepath.Base(runDir), id+"-") || spec.Mounts[1].Target != GuestBridgeRunDir || spec.Mounts[1].Cursor != nil {
		t.Fatalf("run dir mount = %+v, want one of %s in %s at %s", spec.Mounts[1], id, base, GuestBridgeRunDir)
	}
	if info, err := os.Stat(runDir); err != nil || info.Mode().Perm() != 0o700 || !spec.Mounts[1].NoSuidNoDev {
		t.Fatalf("run dir %v, %v, mount %+v, want a private directory without device files", info, err, spec.Mounts[1])
	}
	rt.mtx.Lock()
	sock := rt.instances[id].bridgeSocket
	rt.mtx.Unlock()
	if sock != filepath.Join(runDir, GuestBridgeSocketName) {
		t.Fatalf("bridge socket = %q, want it in %s", sock, runDir)
	}

	// Stop removes the run directory.
	receipt, err := rt.Stop(ctx, id)
	if err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop: receipt=%+v err=%v", receipt, err)
	}
	if left, err := os.ReadDir(base); err != nil || len(left) != 0 {
		t.Fatalf("directories after Stop: %v, %v, want none", left, err)
	}

	// A UnixFS mount without a resolved cursor is refused.
	if _, err := BuildContainerSpec(&forge_sandbox.StartRequest{RuntimeID: "s4fs-mounts-2", Spec: sandboxSpec}); err == nil {
		t.Fatal("BuildContainerSpec accepted an unresolved UnixFS mount")
	}
}
