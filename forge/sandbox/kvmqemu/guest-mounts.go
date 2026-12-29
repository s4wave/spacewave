package sandbox_kvmqemu

import (
	"context"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/go-git/go-billy/v6/osfs"
	"github.com/pkg/errors"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	"github.com/s4wave/spacewave/os/guestbridge"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
)

const (
	// guestMountTimeout bounds the time from launch, or from a lost connection,
	// until the guest has every mount.
	guestMountTimeout = 3 * time.Minute
	// guestMountRetry is the delay between attempts to reach the guest.
	guestMountRetry = 100 * time.Millisecond
)

// errGuestCannotMount is returned for a guest image whose bridge has no mounts.
var errGuestCannotMount = errors.New("kvm-qemu: the guest image does not support mounts")

// guestMounts serves the mounts of one VM into its guest over GuestBridge. The
// guest has no network path, device, or credential for them. A VM never runs on
// without a mount its spec asked for: when one cannot be made, the VM is killed.
type guestMounts struct {
	// mounts are the allowed mounts in spec order.
	mounts []sandbox_mountpolicy.Mount
	// roots are the opened host directories of the host binds.
	roots []*os.Root
	// ready closes once the guest has had every mount.
	ready chan struct{}
	// ended closes when run returns. It is nil until the VM starts.
	ended chan struct{}

	// mtx guards err and released.
	mtx sync.Mutex
	// err is why the mounts could not be made.
	err error
	// released records that roots are closed.
	released bool
}

// openGuestMounts checks req's mounts against hostPaths, the Device's allowlist,
// and opens their sources. It returns nil when the spec has none.
func openGuestMounts(req *forge_sandbox.StartRequest, hostPaths *sandbox_mountpolicy.HostPaths) (*guestMounts, error) {
	// Refuse the request if any one mount is not allowed.
	mounts, err := sandbox_mountpolicy.Resolve(req, hostPaths)
	if err != nil {
		return nil, errors.Wrap(err, "kvm-qemu")
	}
	if len(mounts) == 0 {
		return nil, nil
	}

	// Open the host directories, or none when one cannot be opened.
	g := &guestMounts{mounts: mounts, ready: make(chan struct{})}
	if err := g.openHostRoots(); err != nil {
		g.release()
		return nil, err
	}
	return g, nil
}

// openHostRoots serves each host bind through an opened directory, which keeps the
// guest inside it whatever symlinks the tree holds.
func (g *guestMounts) openHostRoots() error {
	for i := range g.mounts {
		// Skip a mount that has no host directory.
		m := &g.mounts[i]
		if m.Kind != forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND {
			continue
		}

		// Open the directory, which release closes.
		root, err := os.OpenRoot(m.HostPath)
		if err != nil {
			return errors.Wrapf(err, "kvm-qemu: open host directory for %s", m.Target)
		}
		g.roots = append(g.roots, root)

		// Serve the tree below it.
		bfs, err := osfs.FromRoot(root)
		if err != nil {
			return errors.Wrapf(err, "kvm-qemu: serve host directory for %s", m.Target)
		}
		m.Cursor = unixfs_billy.NewBillyFSCursor(bfs, "")
	}
	return nil
}

// start serves the mounts in the background until ctx ends. It does nothing on
// nil.
func (g *guestMounts) start(ctx context.Context, inst *instance) {
	if g == nil {
		return
	}
	g.ended = make(chan struct{})
	go g.run(ctx, inst)
}

// release waits until no mount is served and closes the opened host directories.
// The VM must have exited. It does nothing on nil.
func (g *guestMounts) release() {
	// Wait for run to stop serving.
	if g == nil {
		return
	}
	if g.ended != nil {
		<-g.ended
	}

	// Close the directories once.
	g.mtx.Lock()
	defer g.mtx.Unlock()
	if g.released {
		return
	}
	g.released = true
	for _, root := range g.roots {
		_ = root.Close()
	}
}

// failure returns why the mounts could not be made, or nil.
func (g *guestMounts) failure() error {
	if g == nil {
		return nil
	}
	g.mtx.Lock()
	defer g.mtx.Unlock()
	return g.err
}

// wait blocks until the guest has every mount, the VM exits, or ctx ends.
func (g *guestMounts) wait(ctx context.Context, inst *instance) error {
	if g == nil {
		return nil
	}
	select {
	case <-g.ready:
		return nil
	case <-inst.done:
		if err := g.failure(); err != nil {
			return err
		}
		return errors.Wrapf(forge_sandbox.ErrRuntimeNotFound, "kvm-qemu runtime %q has exited", inst.runtimeID)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run keeps every mount in the guest until ctx ends. It mounts them all again
// when the connection drops, as after the guest restarts its bridge or a restored
// guest finds its old connection dead. It kills the VM when it cannot.
func (g *guestMounts) run(ctx context.Context, inst *instance) {
	defer close(g.ended)
	for {
		// Mount everything within the time a guest may take to boot.
		setupCtx, cancel := context.WithTimeout(ctx, guestMountTimeout)
		served, err := g.mountAll(setupCtx, inst)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			g.mtx.Lock()
			g.err = err
			g.mtx.Unlock()
			inst.signal(syscall.SIGKILL)
			return
		}
		select {
		case <-g.ready:
		default:
			close(g.ready)
		}

		// Hold the mounts until the VM stops or one of them ends.
		ended := waitAnyMount(ctx, served)
		closeMounts(served)
		if !ended {
			return
		}
	}
}

// mountAll connects to the guest and makes every mount in spec order, retrying
// while the guest cannot be reached. It returns the mounts this process serves.
func (g *guestMounts) mountAll(ctx context.Context, inst *instance) ([]*guestbridge_host.Mount, error) {
	//gostyle:timer backoff
	ticker := time.NewTicker(guestMountRetry)
	defer ticker.Stop()
	for {
		// Try once, and stop at a refusal by the guest.
		served, err := g.tryMountAll(ctx, inst)
		if err == nil {
			return served, nil
		}
		if errors.Is(err, errGuestCannotMount) ||
			errors.Is(err, guestbridge_host.ErrMountRefused) ||
			errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
			return nil, err
		}

		// Wait before reaching for the guest again.
		select {
		case <-ctx.Done():
			return nil, errors.Wrap(err, "kvm-qemu: guest mounts not ready in time")
		case <-ticker.C:
		}
	}
}

// tryMountAll makes one attempt at every mount and undoes it on failure.
func (g *guestMounts) tryMountAll(ctx context.Context, inst *instance) ([]*guestbridge_host.Mount, error) {
	// Connect and check that this guest can mount at all.
	client, err := inst.getOrDialBridge(ctx)
	if err != nil {
		return nil, err
	}
	ping, err := client.Ping(ctx, "")
	if err != nil {
		return nil, err
	}
	if !slices.Contains(ping.GetCapabilities(), guestbridge.CapabilityMount) {
		return nil, errGuestCannotMount
	}

	// Make the mounts one by one, since a later one can sit inside an earlier one.
	var served []*guestbridge_host.Mount
	for _, m := range g.mounts {
		if m.Kind == forge_sandbox.MountKind_MOUNT_KIND_TMPFS {
			err = client.MountTmpfs(ctx, m.Target, m.ReadOnly)
		} else {
			var mount *guestbridge_host.Mount
			if mount, err = client.MountUnixFS(ctx, m.Target, m.Cursor, m.ReadOnly); err == nil {
				served = append(served, mount)
			}
		}
		if err != nil {
			closeMounts(served)
			return nil, err
		}
	}
	return served, nil
}

// waitAnyMount blocks until one of served ends, and reports false when ctx ended
// first.
func waitAnyMount(ctx context.Context, served []*guestbridge_host.Mount) bool {
	// Watch every mount until the first one ends.
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	for _, m := range served {
		go func() {
			select {
			case <-m.Done():
				cancel()
			case <-watchCtx.Done():
			}
		}()
	}
	<-watchCtx.Done()
	return ctx.Err() == nil
}

// closeMounts ends served in reverse order.
func closeMounts(served []*guestbridge_host.Mount) {
	for _, m := range slices.Backward(served) {
		m.Close()
	}
}
