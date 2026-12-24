//go:build !windows

package sandbox_kvmqemu_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_kvmqemu "github.com/s4wave/spacewave/forge/sandbox/kvmqemu"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	"github.com/s4wave/spacewave/forge/sandbox/sandboxtest"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
)

// guestMount is one mount a fake guest made.
type guestMount struct {
	// target is the mountpoint.
	target string
	// readOnly is the requested access mode.
	readOnly bool
	// root is the served tree, or nil for a tmpfs.
	root *unixfs.FSHandle
	// unmounted closes once the guest unmounts.
	unmounted chan struct{}
}

// Done never closes: a fake mount has no server that can die.
func (m *guestMount) Done() <-chan struct{} { return nil }

// Unmount records the unmount.
func (m *guestMount) Unmount() error {
	close(m.unmounted)
	return nil
}

// fakeMounter stands in for the guest kernel.
type fakeMounter struct {
	// mounts receives each mount in the order the guest made it.
	mounts chan *guestMount
	// refuse fails every mount when it is set.
	refuse error
}

// MountUnixFS records a tree mount.
func (m *fakeMounter) MountUnixFS(_ context.Context, target string, root *unixfs.FSHandle, readOnly bool) (guest.Mounted, error) {
	if m.refuse != nil {
		return nil, m.refuse
	}
	mount := &guestMount{target: target, readOnly: readOnly, root: root, unmounted: make(chan struct{})}
	m.mounts <- mount
	return mount, nil
}

// MountTmpfs records a tmpfs mount.
func (m *fakeMounter) MountTmpfs(target string, readOnly bool) error {
	m.mounts <- &guestMount{target: target, readOnly: readOnly}
	return m.refuse
}

// next returns the next mount the guest made.
func (m *fakeMounter) next(t *testing.T) *guestMount {
	t.Helper()
	select {
	case mount := <-m.mounts:
		return mount
	case <-time.After(20 * time.Second):
		t.Fatal("the guest made no mount in time")
		return nil
	}
}

// serveGuest runs the guest side of the bridge at socket until stop is called.
func serveGuest(t *testing.T, socket string, mounter guest.Mounter) (stop func()) {
	// Listen where the VM's vsock device would be.
	t.Helper()
	ln, err := (&guestbridge.Address{Kind: guestbridge.TransportUnix, SocketPath: socket}).Listen()
	if err != nil {
		t.Fatal(err)
	}
	srv := guest.NewServer([]string{"/bin/sh"}, nil)
	srv.SetMounter(mounter)

	// Serve until the guest stops, which also drops its connections.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.ServeListener(ctx, ln)
	}()
	stop = func() {
		cancel()
		_ = ln.Close()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

// readGuestFile reads name through a guest's mount.
func readGuestFile(ctx context.Context, m *guestMount, name string) (string, error) {
	file, _, err := m.root.LookupPath(ctx, name)
	if err != nil {
		return "", err
	}
	defer file.Release()
	data := make([]byte, 256)
	n, err := file.ReadAt(ctx, 0, data)
	if n == 0 && err != nil {
		return "", err
	}
	return string(data[:n]), nil
}

// newMountRuntime returns a mock runtime that allows the host paths in allowed.
func newMountRuntime(t *testing.T, baseDir, qemuPath string, allowed ...string) *sandbox_kvmqemu.Runtime {
	// Allow the paths.
	t.Helper()
	hostPaths, err := sandbox_mountpolicy.NewHostPaths(allowed...)
	if err != nil {
		t.Fatal(err)
	}

	// Run the mock QEMU as the host's own.
	return sandbox_kvmqemu.NewRuntimeWithConfig(sandbox_kvmqemu.Config{
		BaseDir:   baseDir,
		HostPaths: hostPaths,
		ProbeHost: func() sandbox_kvmqemu.HostCapabilities {
			return sandbox_kvmqemu.HostCapabilities{GOOS: "linux", KVMAvailable: true, QemuPath: qemuPath}
		},
	})
}

// newHostBuild writes a build named content into dir/build and returns its path.
func newHostBuild(t *testing.T, dir, content string) string {
	t.Helper()
	build := filepath.Join(dir, "build")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "main.js"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return build
}

// TestGuestMounts checks that a VM without any network gets every mount of its
// spec, before any session attaches, and again after its bridge restarts.
func TestGuestMounts(t *testing.T) {
	// Start a guest.
	ctx := t.Context()
	baseDir, qemuPath, allowed := newShortDir(t), writeQMPMockScript(t, t.TempDir()), t.TempDir()
	socket := filepath.Join(baseDir, "gb.sock")
	mounter := &fakeMounter{mounts: make(chan *guestMount, 8)}
	stopGuest := serveGuest(t, socket, mounter)

	// Start its VM with a UnixFS tree, a host bind, and a tmpfs.
	spec := mockSpec(qemuPath)
	spec.GetKvmQemu().GuestBridgeSocket = socket
	spec.Mounts = []*forge_sandbox.Mount{
		{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/build", Target: "/app", ReadOnly: true},
		{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: newHostBuild(t, allowed, "bound"), Target: "/bind", ReadOnly: true},
		{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/scratch"},
	}
	build := sandboxtest.TarRoot(t, map[string]string{"main.js": "space build"})
	t.Cleanup(build.Release)
	rt := newMountRuntime(t, baseDir, qemuPath, allowed, baseDir)
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID: "vm", Spec: spec, MountCursors: map[string]unixfs.FSCursor{"/app": build},
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = rt.StopAll(context.WithoutCancel(ctx)) }()

	// A session opens only after the guest has all three.
	if _, err := rt.Attach(ctx, "vm", &forge_sandbox.Attachment{Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_GUEST_BRIDGE}); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if len(mounter.mounts) != 3 {
		t.Fatalf("attached to a guest with %d mounts, want 3", len(mounter.mounts))
	}
	app, bind, scratch := mounter.next(t), mounter.next(t), mounter.next(t)
	if app.target != "/app" || !app.readOnly || bind.target != "/bind" || !bind.readOnly || scratch.target != "/scratch" || scratch.readOnly {
		t.Fatalf("guest mounts = %+v, %+v, %+v", app, bind, scratch)
	}
	if got, err := readGuestFile(ctx, app, "main.js"); err != nil || got != "space build" {
		t.Fatalf("/app/main.js = %q, %v", got, err)
	}
	if got, err := readGuestFile(ctx, bind, "main.js"); err != nil || got != "bound" {
		t.Fatalf("/bind/main.js = %q, %v", got, err)
	}

	// A restarted bridge gets the mounts again.
	stopGuest()
	<-app.unmounted
	serveGuest(t, socket, mounter)
	app = mounter.next(t)
	if got, err := readGuestFile(ctx, app, "main.js"); err != nil || got != "space build" {
		t.Fatalf("/app/main.js after the bridge restart = %q, %v", got, err)
	}

	// Stopping the VM ends them.
	if receipt, err := rt.Stop(ctx, "vm"); err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop = %+v, %v", receipt, err)
	}
	select {
	case <-app.unmounted:
	case <-time.After(10 * time.Second):
		t.Fatal("the mount outlived the VM")
	}
}

// TestDeniedMountStartsNothing checks that a mount the Device does not allow
// refuses the whole start before any QEMU runs.
func TestDeniedMountStartsNothing(t *testing.T) {
	// Lay out an allowed tree that holds a link to a secret outside it.
	ctx := t.Context()
	baseDir, qemuPath, allowed, secret := newShortDir(t), writeQMPMockScript(t, t.TempDir()), t.TempDir(), t.TempDir()
	if err := os.Symlink(secret, filepath.Join(allowed, "link")); err != nil {
		t.Fatal(err)
	}
	bind := func(source, target string) *forge_sandbox.Mount {
		return &forge_sandbox.Mount{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: source, Target: target}
	}
	good := bind(newHostBuild(t, allowed, "build"), "/app")

	// Each spec holds one allowed mount and one that is not.
	for _, tc := range []struct {
		name  string
		mount *forge_sandbox.Mount
		want  error
	}{
		{name: "outside", mount: bind(secret, "/secret"), want: forge_sandbox.ErrPolicyDenied},
		{name: "parent", mount: bind(filepath.Dir(allowed), "/parent"), want: forge_sandbox.ErrPolicyDenied},
		{name: "symlink", mount: bind(filepath.Join(allowed, "link"), "/link"), want: forge_sandbox.ErrPolicyDenied},
		{name: "dotdot", mount: bind(allowed+"/../"+filepath.Base(secret), "/up"), want: forge_sandbox.ErrPolicyDenied},
		{name: "target", mount: bind(allowed, "/proc/1"), want: sandbox_mountpolicy.ErrTargetDenied},
		{name: "no-cursor", mount: &forge_sandbox.Mount{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/x", Target: "/x"}},
		{name: "cache", mount: &forge_sandbox.Mount{Kind: forge_sandbox.MountKind_MOUNT_KIND_CACHE, Target: "/cache", Cache: &forge_sandbox.CacheMount{
			RepoObjectKey: "repo/app",
			Directory:     &forge_sandbox.CacheMount_Volume{Volume: &forge_sandbox.CacheVolume{Name: "go-build"}},
		}}, want: forge_sandbox.ErrCapabilitiesUnmet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := mockSpec(qemuPath)
			spec.Mounts = []*forge_sandbox.Mount{good, tc.mount}
			rt := newMountRuntime(t, baseDir, qemuPath, allowed)
			_, err := rt.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: tc.name, Spec: spec})
			if err == nil {
				_ = rt.StopAll(ctx)
				t.Fatal("Start accepted a denied mount")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("Start = %v, want %v", err, tc.want)
			}
			if _, err := os.Stat(filepath.Join(baseDir, tc.name, "serial.log")); !os.IsNotExist(err) {
				t.Fatalf("a refused start launched QEMU: %v", err)
			}
		})
	}

	// A Device without an allowlist refuses every host path.
	spec := mockSpec(qemuPath)
	spec.Mounts = []*forge_sandbox.Mount{good}
	if _, err := newMockRuntime(baseDir, qemuPath).Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "closed", Spec: spec}); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("Start without an allowlist = %v, want ErrPolicyDenied", err)
	}
}

// TestBackendHostPaths checks that every host path in a spec's QEMU settings needs
// the Device's permission, and that QEMU gets the path it resolves to.
func TestBackendHostPaths(t *testing.T) {
	// Put a file inside the allowed tree and one outside, with a link to it.
	ctx := t.Context()
	baseDir, qemuPath, allowed, secret := newShortDir(t), writeQMPMockScript(t, t.TempDir()), newShortDir(t), t.TempDir()
	closed, open := newMockRuntime(baseDir, qemuPath), newMountRuntime(t, baseDir, qemuPath, allowed)
	image, other, link := filepath.Join(allowed, "image"), filepath.Join(secret, "image"), filepath.Join(allowed, "link")
	for _, path := range []string{image, other} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}

	// refuse starts a VM with one setting and expects the policy to stop it before
	// it makes its runtime directory.
	refuse := func(t *testing.T, rt *sandbox_kvmqemu.Runtime, set func(*forge_sandbox.KvmQemuBackendConfig, string), path string) {
		// Start the VM.
		t.Helper()
		spec := mockSpec(qemuPath)
		set(spec.GetKvmQemu(), path)
		if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "vm", Spec: spec}); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
			t.Errorf("Start with %s = %v, want ErrPolicyDenied", path, err)
		}

		// Look for what it left.
		if _, err := os.Stat(filepath.Join(baseDir, "vm")); !os.IsNotExist(err) {
			t.Errorf("a refused start with %s left a runtime directory: %v", path, err)
		}
	}

	// Try each setting without an allowlist, and with paths that lead out of one.
	for name, set := range map[string]func(*forge_sandbox.KvmQemuBackendConfig, string){
		"kernel_path":         func(c *forge_sandbox.KvmQemuBackendConfig, p string) { c.KernelPath = p },
		"initramfs_path":      func(c *forge_sandbox.KvmQemuBackendConfig, p string) { c.InitramfsPath = p },
		"disk_path":           func(c *forge_sandbox.KvmQemuBackendConfig, p string) { c.DiskPath = p },
		"config_disk_path":    func(c *forge_sandbox.KvmQemuBackendConfig, p string) { c.ConfigDiskPath = p },
		"guest_bridge_socket": func(c *forge_sandbox.KvmQemuBackendConfig, p string) { c.GuestBridgeSocket = p },
	} {
		t.Run(name, func(t *testing.T) {
			for _, path := range []string{image, filepath.Join(allowed, "new"), other} {
				refuse(t, closed, set, path)
			}
			for _, path := range []string{other, link, filepath.Join(secret, "new"), "image"} {
				refuse(t, open, set, path)
			}
		})
	}

	// Refuse another executable, even one inside the allowlist.
	t.Run("qemu_path", func(t *testing.T) {
		setQemu := func(c *forge_sandbox.KvmQemuBackendConfig, p string) { c.QemuPath = p }
		refuse(t, closed, setQemu, "/bin/sh")
		refuse(t, open, setQemu, image)
		if err := open.CheckHost(ctx, mockSpec(image)); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
			t.Errorf("CheckHost with another QEMU = %v, want ErrPolicyDenied", err)
		}
	})

	// Start with a disk behind a link that stays inside, and a new socket.
	inner := filepath.Join(allowed, "inner")
	if err := os.Symlink("image", inner); err != nil {
		t.Fatal(err)
	}
	spec := mockSpec(qemuPath)
	spec.GetKvmQemu().DiskPath, spec.GetKvmQemu().GuestBridgeSocket = inner, filepath.Join(allowed, "gb.sock")
	if _, err := open.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "vm", Spec: spec}); err != nil {
		t.Fatalf("Start with allowed paths: %v", err)
	}
	defer func() { _ = open.StopAll(context.WithoutCancel(ctx)) }()

	// QEMU got the resolved disk, and the caller's spec is unchanged.
	resolved, err := filepath.EvalSymlinks(image)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(ctx, "ps", "-axww", "-o", "command=").Output()
	if err != nil || !strings.Contains(string(out), "file="+resolved+",format=raw") {
		t.Errorf("QEMU does not run with disk %s: %v", resolved, err)
	}
	if got := spec.GetKvmQemu().GetDiskPath(); got != inner {
		t.Errorf("Start changed the caller's disk path to %s", got)
	}
}

// TestGuestRefusesMount checks that a VM whose guest cannot make its mounts is
// killed, and that its Wait says why.
func TestGuestRefusesMount(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mounter guest.Mounter
		want    string
	}{
		{name: "failed", mounter: &fakeMounter{mounts: make(chan *guestMount, 8), refuse: errors.New("no fuse device")}, want: "no fuse device"},
		{name: "unsupported", want: "does not support mounts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Start a VM whose guest refuses.
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			baseDir, qemuPath, allowed := newShortDir(t), writeQMPMockScript(t, t.TempDir()), t.TempDir()
			socket := filepath.Join(baseDir, "gb.sock")
			serveGuest(t, socket, tc.mounter)
			spec := mockSpec(qemuPath)
			spec.GetKvmQemu().GuestBridgeSocket = socket
			spec.Mounts = []*forge_sandbox.Mount{
				{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: newHostBuild(t, allowed, "build"), Target: "/app"},
			}
			rt := newMountRuntime(t, baseDir, qemuPath, allowed, baseDir)
			res, err := rt.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "vm", Spec: spec})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer func() { _ = rt.StopAll(context.WithoutCancel(ctx)) }()

			// The VM ends with the guest's reason, and no session opens.
			if _, _, err := res.Wait(ctx); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Wait = %v, want %q", err, tc.want)
			}
			if _, err := rt.Attach(ctx, "vm", &forge_sandbox.Attachment{Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_TERMINAL}); err == nil {
				t.Fatal("Attach opened a session on a VM without its mounts")
			}
			waitNoQEMU(t, baseDir, "vm")
		})
	}
}
