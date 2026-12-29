package sandbox_s4fsns

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/forge/sandbox/sandboxtest"
	os_container "github.com/s4wave/spacewave/os/container"
)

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
	mountCursor := sandboxtest.TarRoot(t, map[string]string{"etc/": ""})
	sandboxSpec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		Entrypoint:     []string{"/usr/bin/spacewave-guestbridge"},
		MilliCpu:       250,
		MemoryBytes:    64 << 20,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/docs", Target: "/data"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/scratch"},
		},
		Backend: &forge_sandbox.SandboxSpec_S4FsNs{S4FsNs: &forge_sandbox.S4FsNsBackendConfig{}},
	}
	const id = "s4fs-mounts-1"
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:    id,
		RootCursor:   sandboxtest.TarRoot(t, map[string]string{"etc/": ""}),
		MountCursors: map[string]unixfs.FSCursor{"/data": mountCursor},
		Spec:         sandboxSpec,
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// The UnixFS mount carries its cursor, the tmpfs is not dropped, and the run
	// directory is bound last.
	spec := <-specCh
	if len(spec.Mounts) != 3 {
		t.Fatalf("mounts = %+v, want the UnixFS mount, the tmpfs and the run directory", spec.Mounts)
	}
	if spec.Mounts[1].Target != "/scratch" || !spec.Mounts[1].Tmpfs {
		t.Fatalf("tmpfs mount = %+v, want a tmpfs at /scratch", spec.Mounts[1])
	}
	if spec.Mounts[0].Target != "/data" || spec.Mounts[0].Cursor != mountCursor {
		t.Fatalf("unixfs mount = %+v, want /data with its cursor", spec.Mounts[0])
	}

	// The run directory is this run's own and private.
	runDir := spec.Mounts[2].Source
	if filepath.Dir(runDir) != base || !strings.HasPrefix(filepath.Base(runDir), id+"-") || spec.Mounts[2].Target != GuestBridgeRunDir || spec.Mounts[2].Cursor != nil {
		t.Fatalf("run dir mount = %+v, want one of %s in %s at %s", spec.Mounts[2], id, base, GuestBridgeRunDir)
	}
	if info, err := os.Stat(runDir); err != nil || info.Mode().Perm() != 0o700 || !spec.Mounts[2].NoSuidNoDev {
		t.Fatalf("run dir %v, %v, mount %+v, want a private directory without device files", info, err, spec.Mounts[2])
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
	if _, err := BuildContainerSpec(&forge_sandbox.StartRequest{RuntimeID: "s4fs-mounts-2", Spec: sandboxSpec}, nil); err == nil {
		t.Fatal("BuildContainerSpec accepted an unresolved UnixFS mount")
	}
}

// TestReadOnlyUnixFSMountUsesCopyOnWrite verifies that a read-only UnixFS mount
// becomes a writable copy-on-write cursor mount with no host scratch directory,
// while a writable UnixFS mount stays direct.
func TestReadOnlyUnixFSMountUsesCopyOnWrite(t *testing.T) {
	roCursor := sandboxtest.TarRoot(t, map[string]string{"src/hello.txt": "hello\n"})
	rwCursor := sandboxtest.TarRoot(t, map[string]string{"out/note.txt": "note\n"})
	sandboxSpec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		Entrypoint:     []string{"/usr/bin/spacewave-guestbridge"},
		MilliCpu:       250,
		MemoryBytes:    64 << 20,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/work", Target: "/workspace", ReadOnly: true},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/out", Target: "/out", ReadOnly: false},
		},
		Backend: &forge_sandbox.SandboxSpec_S4FsNs{S4FsNs: &forge_sandbox.S4FsNsBackendConfig{}},
	}

	spec, err := BuildContainerSpec(&forge_sandbox.StartRequest{
		RuntimeID:    "s4fs-ro-cow-1",
		RootCursor:   sandboxtest.TarRoot(t, map[string]string{"etc/": ""}),
		MountCursors: map[string]unixfs.FSCursor{"/workspace": roCursor, "/out": rwCursor},
		Spec:         sandboxSpec,
	}, nil)
	if err != nil {
		t.Fatalf("BuildContainerSpec: %v", err)
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("ContainerSpec.Validate: %v", err)
	}
	if len(spec.Mounts) != 2 {
		t.Fatalf("mounts len = %d, want 2", len(spec.Mounts))
	}

	// Read-only UnixFS becomes writable CoW over the read-only Space cursor.
	ro := spec.Mounts[0]
	if ro.Target != "/workspace" || ro.Cursor != roCursor || ro.ReadOnly || !ro.CopyOnWrite {
		t.Fatalf("read-only unixfs mount = %+v, want writable CopyOnWrite cursor", ro)
	}
	if spec.ScratchDir != "" {
		t.Fatalf("ScratchDir = %q, want empty for cursor CoW mount", spec.ScratchDir)
	}

	// Writable UnixFS remains direct (no CoW overlay).
	rw := spec.Mounts[1]
	if rw.Target != "/out" || rw.Cursor != rwCursor || rw.ReadOnly || rw.CopyOnWrite {
		t.Fatalf("writable unixfs mount = %+v, want direct writable cursor", rw)
	}
}
