//go:build linux

package sandbox_s4fsns

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	"github.com/s4wave/spacewave/forge/sandbox/sandboxtest"
	os_container "github.com/s4wave/spacewave/os/container"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
)

// newIdleRuntime returns a runtime whose workloads do nothing until Stop, in a
// directory with a path short enough for a Unix socket.
func newIdleRuntime(t *testing.T) *Runtime {
	// Replace the namespace runner, which needs /dev/s4fs.
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "sw-s4ns-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	rt := NewRuntime(base, nil)
	rt.hostCheck = nil
	rt.execFn = func(ctx context.Context, _ *os_container.ContainerSpec, _, _ unixfs.FSCursor, _ string) (*os_container.ExecResult, error) {
		<-ctx.Done()
		return &os_container.ExecResult{Cleanup: os_container.ExecCleanup{RuntimeStopped: true, UnmountedRoot: true}}, nil
	}
	return rt
}

// startIdle starts a run and returns its instance.
func startIdle(t *testing.T, rt *Runtime, id string) *instance {
	t.Helper()
	if _, err := rt.Start(t.Context(), &forge_sandbox.StartRequest{
		RuntimeID:  id,
		RootCursor: sandboxtest.TarRoot(t, map[string]string{"etc/": ""}),
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/init"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
		},
	}); err != nil {
		t.Fatal(err)
	}
	return rt.mustLookupInstance(t, id)
}

// serveGuest serves a guest bridge at path and returns a function that stops it.
func serveGuest(t *testing.T, path string) func() {
	// Listen before returning, so a dial finds the socket.
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	srv := guest.NewServer(nil, nil)
	go func() {
		defer close(done)
		_ = srv.ServeListener(ctx, ln)
	}()
	return func() {
		cancel()
		<-done
		_ = srv.Close(context.Background())
	}
}

// TestBridgeSocketLinkRefused checks that a workload cannot make the host dial
// another sandbox's socket through a link in its run directory.
func TestBridgeSocketLinkRefused(t *testing.T) {
	// Run an attacker beside a victim that serves a real guest bridge.
	rt := newIdleRuntime(t)
	attacker, victim := startIdle(t, rt, "attacker"), startIdle(t, rt, "victim")
	defer serveGuest(t, victim.bridgeSocket)()
	defer serveGuest(t, filepath.Join(attacker.runDir, "local.sock"))()
	attach := func(id string) error {
		_, err := rt.Attach(t.Context(), id, &forge_sandbox.Attachment{Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_COMMAND})
		return err
	}

	// Refuse absolute, relative and local links.
	for _, link := range []string{
		victim.bridgeSocket,
		filepath.Join("..", filepath.Base(victim.runDir), GuestBridgeSocketName),
		"local.sock",
	} {
		if err := os.Symlink(link, attacker.bridgeSocket); err != nil {
			t.Fatal(err)
		}
		if err := attach("attacker"); err == nil || !strings.Contains(err.Error(), "not a socket") {
			t.Errorf("attach through a link to %s = %v, want a refusal", link, err)
		}
		if err := os.Remove(attacker.bridgeSocket); err != nil {
			t.Fatal(err)
		}
	}

	// Refuse a plain file, and reach the victim's real socket.
	if err := os.WriteFile(attacker.bridgeSocket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := attach("attacker"); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Errorf("attach to a plain file = %v, want a refusal", err)
	}
	if err := attach("victim"); err != nil {
		t.Errorf("attach to a real socket = %v", err)
	}
	for _, id := range []string{"attacker", "victim"} {
		if _, err := rt.Stop(t.Context(), id); err != nil {
			t.Error(err)
		}
	}
}

// TestHostMountsHaveNoSuidNoDev checks that every host path a workload may write,
// a cache, a host bind and the Space socket, is mounted without device files.
func TestHostMountsHaveNoSuidNoDev(t *testing.T) {
	// Allow one host directory, which also holds the Space socket.
	data := t.TempDir()
	socket := filepath.Join(data, "space.sock")
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hostPaths, err := sandbox_mountpolicy.NewHostPaths(data)
	if err != nil {
		t.Fatal(err)
	}

	// Mount one of each.
	spec, err := BuildContainerSpec(&forge_sandbox.StartRequest{
		RuntimeID: "run",
		CacheDirs: map[string]string{"/cache": "/var/cache/one", "/shared": "/var/cache/two"},
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
			Entrypoint:     []string{"/init"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
			Backend: &forge_sandbox.SandboxSpec_S4FsNs{
				S4FsNs: &forge_sandbox.S4FsNsBackendConfig{SpaceSocketPath: socket},
			},
			Mounts: []*forge_sandbox.Mount{
				{Kind: forge_sandbox.MountKind_MOUNT_KIND_CACHE, Target: "/cache", Cache: &forge_sandbox.CacheMount{
					RepoObjectKey: "repo/app",
					Directory:     &forge_sandbox.CacheMount_Volume{Volume: &forge_sandbox.CacheVolume{Name: "go-build"}},
				}},
				{Kind: forge_sandbox.MountKind_MOUNT_KIND_CACHE, Target: "/shared", ReadOnly: true, Cache: &forge_sandbox.CacheMount{
					RepoObjectKey: "repo/app",
					Directory:     &forge_sandbox.CacheMount_Volume{Volume: &forge_sandbox.CacheVolume{Name: "go-mod"}},
				}},
				{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: data, Target: "/data"},
			},
		},
	}, hostPaths)
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Mounts) != 4 {
		t.Fatalf("mounts = %+v, want four", spec.Mounts)
	}

	// Keep changes to the read-only cache out of it, and special files out of all.
	if spec.Mounts[0].CopyOnWrite || !spec.Mounts[1].CopyOnWrite || spec.Mounts[1].ReadOnly {
		t.Errorf("cache mounts = %+v", spec.Mounts[:2])
	}
	for _, m := range spec.Mounts {
		if !m.NoSuidNoDev {
			t.Errorf("mount at %s allows set-user-ID and device files", m.Target)
		}
	}
}

// TestSpecBridgeSocket checks that the bridge socket a spec names needs the
// Device's permission before anything starts, and that the host never follows a
// link the workload put in its place.
func TestSpecBridgeSocket(t *testing.T) {
	// Make an allowed directory with a path short enough for a Unix socket.
	rt := newIdleRuntime(t)
	dir, err := os.MkdirTemp("/tmp", "sw-gb-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	allowed := filepath.Join(dir, "allowed")
	if err := os.Mkdir(allowed, 0o700); err != nil {
		t.Fatal(err)
	}

	// Serve one guest bridge in it and one outside.
	socket, outside := filepath.Join(allowed, "gb.sock"), filepath.Join(dir, "other.sock")
	defer serveGuest(t, socket)()
	defer serveGuest(t, outside)()
	var gitRPC func(context.Context, string, string, []byte) ([]byte, error)
	start := func(id, socket string) error {
		_, err := rt.Start(t.Context(), &forge_sandbox.StartRequest{
			RuntimeID:  id,
			SpaceID:    "space-1",
			GitRPC:     gitRPC,
			RootCursor: sandboxtest.TarRoot(t, map[string]string{"etc/": ""}),
			Spec: &forge_sandbox.SandboxSpec{
				IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
				Entrypoint:     []string{"/init"},
				MilliCpu:       250,
				MemoryBytes:    64 << 20,
				Backend: &forge_sandbox.SandboxSpec_S4FsNs{
					S4FsNs: &forge_sandbox.S4FsNsBackendConfig{GuestBridgeSocket: socket},
				},
			},
		})
		return err
	}

	// Refuse any socket without an allowlist, and one outside a set allowlist.
	if err := start("closed", socket); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Errorf("Start without an allowlist = %v, want ErrPolicyDenied", err)
	}
	if rt.hostPaths, err = sandbox_mountpolicy.NewHostPaths(allowed); err != nil {
		t.Fatal(err)
	}
	if err := start("outside", outside); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Errorf("Start with a socket outside the allowlist = %v, want ErrPolicyDenied", err)
	}
	if left, err := os.ReadDir(rt.mountBaseDir); err != nil || len(left) != 0 {
		t.Errorf("a refused start left %v, %v", left, err)
	}

	// Reach the allowed socket, also when it appears only after the start.
	attach := func(id string) error {
		_, err := rt.Attach(t.Context(), id, &forge_sandbox.Attachment{Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_COMMAND})
		return err
	}
	late := filepath.Join(allowed, "late.sock")
	for id, path := range map[string]string{"early": socket, "late": late, "swapped": filepath.Join(allowed, "swapped.sock")} {
		if err := start(id, path); err != nil {
			t.Fatal(err)
		}
	}
	defer serveGuest(t, late)()
	for _, id := range []string{"early", "late"} {
		if err := attach(id); err != nil {
			t.Errorf("attach to the %s socket = %v", id, err)
		}
	}

	// Refuse a link to the socket outside, put there after the start.
	if err := os.Symlink(outside, filepath.Join(allowed, "swapped.sock")); err != nil {
		t.Fatal(err)
	}
	if err := attach("swapped"); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Errorf("attach through a link = %v, want a refusal", err)
	}

	// Reach the named socket too when Git RPCs give the sandbox a run directory.
	gitRPC = func(context.Context, string, string, []byte) ([]byte, error) { return nil, nil }
	if err := start("git", socket); err != nil {
		t.Fatal(err)
	}
	if err := attach("git"); err != nil {
		t.Errorf("attach beside Git RPCs = %v", err)
	}
	for _, id := range []string{"early", "late", "swapped", "git"} {
		if _, err := rt.Stop(t.Context(), id); err != nil {
			t.Error(err)
		}
	}
}

// TestRunDirsNeverShared checks that two runs with one runtime ID, as two Spaces
// can have, get different directories.
func TestRunDirsNeverShared(t *testing.T) {
	// Give two runtimes one base directory.
	rt, other := newIdleRuntime(t), newIdleRuntime(t)
	other.mountBaseDir = rt.mountBaseDir
	first, second := startIdle(t, rt, "sandbox-1"), startIdle(t, other, "sandbox-1")
	if first.runDir == second.runDir || first.mountDir == second.mountDir {
		t.Errorf("runs share %s or %s", first.runDir, first.mountDir)
	}
	for _, r := range []*Runtime{rt, other} {
		if _, err := r.Stop(t.Context(), "sandbox-1"); err != nil {
			t.Error(err)
		}
	}
}

// TestStopDuringDialLeaksNoClient races Stop with a dial and checks that no
// client outlives the run.
func TestStopDuringDialLeaksNoClient(t *testing.T) {
	// Race them many times, since either may win.
	rt := newIdleRuntime(t)
	for range 500 {
		// Stop as soon as the dial connected, which is before it stores the client.
		inst := startIdle(t, rt, "run")
		ln, err := net.Listen("unix", inst.bridgeSocket)
		if err != nil {
			t.Fatal(err)
		}
		dialed := make(chan *guestbridge_host.Client, 1)
		go func() {
			client, _ := inst.getOrDialBridge(context.Background())
			dialed <- client
		}()
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_, err = rt.Stop(t.Context(), "run")
		client := <-dialed
		if err != nil {
			t.Fatal(err)
		}

		// A client that was handed out must be closed, and a later dial refused.
		if client != nil && !client.Closed() {
			t.Fatal("a client outlived Stop")
		}
		if _, err := inst.getOrDialBridge(t.Context()); !errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
			t.Fatalf("dial after Stop = %v", err)
		}
		_ = conn.Close()
		_ = ln.Close()
	}
}
