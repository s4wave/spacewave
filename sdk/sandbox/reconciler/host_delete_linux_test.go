//go:build linux && !tinygo

package s4wave_sandbox_reconciler

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	sandbox_s4fsns "github.com/s4wave/spacewave/forge/sandbox/s4fsns"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// hostSandboxHelperEnv makes TestHostSandboxHelper act as a sandbox workload.
const hostSandboxHelperEnv = "SPACEWAVE_HOST_SANDBOX_HELPER"

// TestHostSandboxHelper is the workload TestDeletedSandboxStopsOnHost runs in a
// sandbox. It reports what /tmp is and then blocks until it is killed. It does
// nothing in the test process itself.
func TestHostSandboxHelper(t *testing.T) {
	// Connect to the test only when the sandbox runs this test.
	if os.Getenv(hostSandboxHelperEnv) == "" {
		return
	}
	conn, err := net.Dial("unix", "/host/ready.sock")
	if err != nil {
		t.Fatal(err)
	}

	// Report whether /tmp is a tmpfs, then wait.
	report := "tmpfs"
	var st unix.Statfs_t
	if err := unix.Statfs("/tmp", &st); err != nil || st.Type != unix.TMPFS_MAGIC {
		report = "other"
	}
	if _, err := conn.Write([]byte(report)); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, conn)
}

// TestDeletedSandboxStopsOnHost runs a real s4fs-ns sandbox from a World object,
// deletes the object, and verifies one reconcile pass ends its process and
// removes its mountpoint and cgroup. It needs a host that can run s4fs-ns.
func TestDeletedSandboxStopsOnHost(t *testing.T) {
	// Skip where this process cannot run s4fs-ns.
	ctx := t.Context()
	mounts, host := t.TempDir(), t.TempDir()
	hostPaths, err := sandbox_mountpolicy.NewHostPaths(host)
	if err != nil {
		t.Fatal(err)
	}
	rt := sandbox_s4fsns.NewRuntimeWithConfig(sandbox_s4fsns.Config{MountBaseDir: mounts, HostPaths: hostPaths})
	if err := rt.CheckHost(ctx, nil); err != nil {
		t.Skip(err)
	}

	// Set up an in-memory World.
	le := logrus.NewEntry(logrus.StandardLogger())
	btb, err := hydra_testbed.NewTestbed(ctx, le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(btb.Release)
	tb, err := world_testbed.NewTestbed(btb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Create the sandbox's empty root.
	now := time.Now().UTC()
	if _, _, err := unixfs_world.FsInit(ctx, tb.WorldState, "", "fs/root", unixfs_world.FSType_FSType_FS_NODE, nil, false, now); err != nil {
		t.Fatal(err)
	}

	// Share this test binary and a socket with the sandbox.
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, "helper"), self, 0o700); err != nil { //nolint:gosec // an executable
		t.Fatal(err)
	}
	ready, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(host, "ready.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()

	// Reconcile the World with the s4fs-ns backend.
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	reconciler := New(le, nil, tb.Engine, tb.WorldState, peer.ID("worker-peer"), "forge/worker/1", "device/host", reg, nil)
	t.Cleanup(func() { reconciler.Close(context.Background()) })

	// Create and boot the sandbox.
	const objKey = "sandbox/host-delete"
	spec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Unixfs{Unixfs: &forge_sandbox.UnixfsRoot{ObjectKey: "fs/root"}},
		},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/host/helper", "-test.run=^TestHostSandboxHelper$"},
		Env:            map[string]string{hostSandboxHelperEnv: "1"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: host, Target: "/host"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
		},
	}
	for _, op := range []world.Operation{
		s4wave_sandbox.NewCreateSandboxOp(objKey, objKey, spec, "", now),
		s4wave_sandbox.NewSetSandboxStateOp(objKey, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING, "", false, now),
	} {
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil {
			t.Fatalf("ApplyWorldOp(%s): %v", op.TypeID(), err)
		}
	}
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatal(err)
	}

	// Wait for the workload.
	if err := ready.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := ready.Accept()
	if err != nil {
		t.Fatalf("the sandbox did not start: %v", err)
	}
	defer conn.Close()

	// Require a tmpfs at the sandbox's /tmp.
	report := make([]byte, 5)
	if _, err := io.ReadFull(conn, report); err != nil || string(report) != "tmpfs" {
		t.Fatalf("/tmp in the sandbox is %q, err %v, want tmpfs", report, err)
	}

	// Find the sandbox's cgroup and require its limits.
	cgroups, err := filepath.Glob("/sys/fs/cgroup/spacewave-sandbox/sandbox-host-delete-g*")
	if err != nil || len(cgroups) != 1 {
		t.Fatalf("cgroups = %v, err %v, want one", cgroups, err)
	}
	for file, want := range map[string]string{"cpu.max": "100000 100000\n", "memory.max": "268435456\n"} {
		if got, err := os.ReadFile(filepath.Join(cgroups[0], file)); err != nil || string(got) != want {
			t.Fatalf("%s = %q, err %v, want %q", file, got, err, want)
		}
	}

	// Delete the object and run one pass.
	if deleted, err := tb.WorldState.DeleteObject(ctx, objKey); err != nil || !deleted {
		t.Fatalf("DeleteObject: deleted=%v err=%v", deleted, err)
	}
	if _, err := reconciler.ReconcilePass(ctx); err != nil {
		t.Fatal(err)
	}

	// Require the workload's end of the socket to be closed and nothing left.
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Read(report); err != io.EOF {
		t.Fatalf("read after delete = %d, %v, want EOF from an ended process", n, err)
	}
	if _, err := os.Stat(cgroups[0]); !os.IsNotExist(err) {
		t.Fatalf("cgroup after delete: %v, want not exist", err)
	}
	left, err := os.ReadDir(mounts)
	if err != nil || len(left) != 0 {
		t.Fatalf("mountpoints after delete = %v, err %v, want none", left, err)
	}
}
