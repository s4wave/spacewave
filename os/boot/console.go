//go:build linux

package boot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/os/hw"
	os_image "github.com/s4wave/spacewave/os/image"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// RunConsole composes a verified read-only system image, a writable Data
// filesystem and kernel mounts for one trusted serial shell in guest PID1.
// Backing stores and init's runtime remain outside the served roots. First boot
// creates the data Volume, and so its key, once the image verifies. RunConsole
// never resets or migrates a store. Hosted probes keep their separate Run.
// Native comparison access, when requested, exposes only /store/native-bench at
// /tmp/native-bench. That existing private folder must not hold database files.
// A request on requests, SIGTERM to reboot and any other signal to power off,
// asks for ordered cleanup while healthy FUSE remains live. Cancelling ctx
// represents failure and disconnects FUSE before containment. The returned Stop
// says how the machine should stop. A boot on trial returns Reboot on any
// failure before the trial is accepted, and on its deadline, so the next boot
// rolls back. A deadline passed before the shell starts restarts the machine at
// once.
func RunConsole(ctx context.Context, requests <-chan os.Signal, system, data, config, terminal string, nativeBench bool) (stop Stop, retErr error) {
	// Refuse hosted invocation before opening storage or changing any mount.
	if os.Getpid() != 1 {
		return PowerOff, errors.New("console requires actual guest PID1; use probe for hosted checks")
	}
	if system == "" || data == "" {
		return PowerOff, errors.New("console requires SPACEWAVE_OS_STORE and SPACEWAVE_OS_DATA directories")
	}
	println("Starting console: opening system and data files.")

	// Retain independent bootstrap paths. Never remove a tree after failed
	// unmount.
	base, err := os.MkdirTemp("/tmp", "spacewave-console-")
	if err != nil {
		return PowerOff, err
	}
	removeBase := true
	defer func() {
		if removeBase {
			retErr = errors.Join(retErr, os.RemoveAll(base))
		}
	}()

	// Read init from independent bootstrap storage, never its served image.
	executable, err := os.Executable()
	if err != nil {
		return PowerOff, err
	}
	file, err := os.Open(executable)
	if err != nil {
		return PowerOff, err
	}
	defer func() { retErr = errors.Join(retErr, file.Close()) }()

	// Supply the privileged mount-helper handshake from the static bootstrap.
	if err := os.Symlink(executable, filepath.Join(base, "fusermount3")); err != nil {
		return PowerOff, err
	}
	oldPath := os.Getenv("PATH")
	if err := os.Setenv("PATH", base); err != nil {
		return PowerOff, err
	}
	defer func() { retErr = errors.Join(retErr, os.Setenv("PATH", oldPath)) }()

	// Pin the signers, then select the revision to serve: the accepted one,
	// or a staged trial on its one attempt, each verified against the pin.
	pinned, err := PinSigners(system, data)
	if err != nil {
		return PowerOff, err
	}
	le := logrus.NewEntry(logrus.New())
	sel, err := SelectRevisionWithBootSet(ctx, le, system, BootSetMountDir(), pinned)
	if err != nil {
		return PowerOff, err
	}

	// If boot-time recovery just flipped the durable boot-set selector to match
	// accepted, reboot cleanly into the newly promoted kernel/initramfs before
	// opening or verifying the rootfs against the older running init binary.
	if sel.RebootRequired {
		println("SPACEWAVE_OS_REBOOT_FOR_BOOT_SET root=" + sel.Image.GetRootRef().MarshalString())
		return Reboot, nil
	}

	// Never serve or accept an untried boot set: if a staged trial boot set
	// exists but reliable firmware/kernel evidence does not confirm it booted,
	// reboot (non-tryboot) immediately so the next boot rolls back cleanly.
	if sel.TrialBootMismatch {
		println("SPACEWAVE_OS_TRIAL_BOOT_MISMATCH_REBOOT root=" + sel.Image.GetRootRef().MarshalString())
		return Reboot, ErrUntriedBootSet
	}

	// A trial's deadline runs from here, and a trial that fails before the
	// trial settles reboots. The trial's next boot rolls back.
	var trial *trialRun
	if sel.OnTrial() {
		trial = newTrialRun(sel.AcceptArgs(system))
		defer trial.close()
		defer func() {
			if retErr != nil && trial.unsettled() {
				stop = Reboot
			}
		}()
	}

	// Verify every required image file/link before mounting or opening writable data.
	root, err := OpenRoot(ctx, le, system, sel.Image)
	if err != nil {
		return PowerOff, err
	}
	usersStopped := true
	defer func() {
		if usersStopped {
			retErr = errors.Join(retErr, root.Close())
		}
	}()

	// Complete the read-only image check before touching the writable filesystem.
	if err := root.VerifyImage(ctx, file); err != nil {
		return PowerOff, err
	}
	println("SPACEWAVE_OS_FROZEN")

	// Open the data store (Space/UnixFS Volume by default, or direct local
	// ext4/xfs/btrfs mount when SPACEWAVE_OS_DATA_MODE=direct).
	directMode := os.Getenv("SPACEWAVE_OS_DATA_MODE") == "direct"
	var d *Data
	var directData *DirectDataMount
	if directMode {
		directData, err = OpenDirectDataMount(filepath.Join(data, "direct"))
		if err != nil {
			return PowerOff, err
		}
		println("SPACEWAVE_OS_DATA_DIRECT path=" + directData.dir)
	} else {
		d, err = EnsureData(ctx, le, data)
		if err != nil {
			return PowerOff, err
		}
		defer func() {
			if usersStopped {
				retErr = errors.Join(retErr, d.Close())
			}
		}()
	}

	// Configuration has a separate persistent binding from repository files.
	var configuration *Data
	if config != "" {
		configuration, err = OpenData(ctx, le, config)
		if err != nil {
			return PowerOff, err
		}
		defer func() {
			if usersStopped {
				retErr = errors.Join(retErr, configuration.Close())
			}
		}()
		if d != nil {
			if err := d.ensureConfigMountpoint(ctx); err != nil {
				return PowerOff, err
			}
		}
	}
	if d != nil {
		println("SPACEWAVE_OS_BINDING role=files volume=" + d.VolumeID() + " object=" + dataRootKey)
	}
	if configuration != nil {
		println("SPACEWAVE_OS_BINDING role=config volume=" + configuration.VolumeID() + " object=" + dataRootKey)
	}

	// Watch both storage owners. Neither may close below filesystem users.
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchCtx, stopWatch := context.WithCancel(context.Background())
	var watchers sync.WaitGroup
	for _, store := range []*Data{d, configuration} {
		if store != nil {
			watchers.Go(func() {
				err := store.Wait(watchCtx)
				if watchCtx.Err() == nil {
					cancel(err)
				}
			})
		}
	}
	defer func() { stopWatch(); watchers.Wait() }()

	// Reverse mount acquisition on every partial startup and after process reaping.
	var stopping atomic.Bool
	var mounts []*consoleMount
	var kernelMounts []string
	defer func() {
		// Keep stores and mounts live if containment could not prove users stopped.
		if !usersStopped {
			removeBase = false
			return
		}

		// Stop nested kernel users before joining either borrowed FUSE root.
		stopping.Store(true)
		for _, path := range slices.Backward(kernelMounts) {
			if err := unix.Unmount(path, 0); err != nil {
				removeBase = false
				retErr = errors.Join(retErr, err, unix.Unmount(path, unix.MNT_DETACH))
			}
		}
		for _, mount := range slices.Backward(mounts) {
			if err := mount.close(); err != nil {
				removeBase = false
				retErr = errors.Join(retErr, err)
			}
		}
		println("SPACEWAVE_OS_CONSOLE_SERVERS_JOINED")
		retErr = errors.Join(retErr, context.Cause(runCtx))
	}()

	// Serve the immutable image first so its existing /data mountpoint is available.
	rootPath := filepath.Join(base, "root")
	if err := os.Mkdir(rootPath, 0o755); err != nil {
		return PowerOff, err
	}

	// Mount the immutable image before its writable data and configuration roots.
	mount, err := mountConsoleFS(runCtx, cancel, &stopping, le, rootPath, root.Handle(), true)
	if err != nil {
		return PowerOff, err
	}
	mounts = append(mounts, mount)
	if directData != nil {
		dataPath := filepath.Join(rootPath, "data")
		if err := unix.Mount(directData.dir, dataPath, "", unix.MS_BIND, ""); err != nil {
			return PowerOff, err
		}
		kernelMounts = append(kernelMounts, dataPath)
	}
	for _, target := range []struct {
		// path is the explicit guest mountpoint for this binding.
		path string
		// data owns the writable root borrowed by the mount.
		data *Data
	}{{filepath.Join(rootPath, "data"), d}, {filepath.Join(rootPath, "data/config"), configuration}} {
		if target.data == nil {
			continue
		}
		mount, err := target.data.mountConsole(runCtx, cancel, &stopping, le, target.path)
		if err != nil {
			return PowerOff, err
		}
		mounts = append(mounts, mount)
	}

	// Kernel interfaces and scratch storage overlay only the image's mountpoints.
	for _, target := range []struct {
		// path is relative to the served root.
		path string
		// fs selects the kernel filesystem.
		fs string
		// options supplies fixed kernel mount options.
		options string
	}{{"dev", "devtmpfs", "mode=0755"}, {"proc", "proc", ""}, {"tmp", "tmpfs", "mode=1777"}, {"dev/pts", "devpts", "newinstance,ptmxmode=0666,mode=0620"}} {
		path := filepath.Join(rootPath, target.path)
		if target.path == "dev/pts" {
			if err := os.MkdirAll(path, 0o755); err != nil {
				return PowerOff, err
			}
		}
		if err := unix.Mount(target.fs, path, target.fs, unix.MS_NOSUID, target.options); err != nil {
			return PowerOff, err
		}
		kernelMounts = append(kernelMounts, path)
	}

	// Expose an explicitly prepared private comparison folder, never /store itself.
	if nativeBench {
		info, err := os.Lstat("/store/native-bench")
		if err != nil {
			return PowerOff, err
		}
		if !info.IsDir() || info.Mode().Perm() != 0o700 {
			return PowerOff, errors.New("native comparison requires an existing private /store/native-bench directory (mode 0700)")
		}
		target := filepath.Join(rootPath, "tmp/native-bench")
		if err := os.Mkdir(target, 0o700); err != nil {
			return PowerOff, err
		}
		if err := bindMount("/store/native-bench", target, false, &kernelMounts); err != nil {
			return PowerOff, err
		}
	}

	// Start Wi-Fi asynchronously if the install card carries wifi.conf, sync
	// the wall clock via SNTP on no-RTC boards, and start any compiled-in
	// board/enclosure hardware modules.
	wifiStarted := startWifiFromCard(system)
	syncClockAsync()
	hw.StartAll(ctx)

	// The kernel's DHCP lease records the resolvers. The image's
	// resolv.conf is only its mountpoint. When Wi-Fi is active, bind a writable
	// resolver file so udhcpc updates DNS live inside the chroot.
	if err := bindResolver(rootPath, wifiStarted, &kernelMounts); err != nil {
		return PowerOff, errors.Join(errors.New("resolver /etc/resolv.conf"), err)
	}

	// An image holding the daemon also gets its state beside the data Volume
	// and, when the card carries one, the bootstrap grant.
	daemonArgs, err := bindDaemon(system, data, rootPath, &kernelMounts)
	if err != nil {
		return PowerOff, err
	}

	// Start the in-guest GuestBridge vsock server when enabled on the kernel
	// command line and packaged in the signed image.
	guestBridgeArgs, err := bindGuestBridge(rootPath)
	if err != nil {
		return PowerOff, err
	}

	// A trial is accepted once its daemon is ready, or at once without one.
	// A ready daemon may serve an os/system node, so the console then stages
	// the node's release, once no trial is pending.
	state := ""
	var stage []string
	if daemonArgs != nil {
		state = filepath.Join(data, "daemon")
		if bootSetDir := BootSetMountDir(); bootSetDir != "" {
			stage = StageReleaseArgsWithBootSet(system, data, bootSetDir)
		} else {
			stage = StageReleaseArgs(system, data)
		}
	}
	ready, stopReady, err := trial.watchReady(state)
	if err != nil {
		return PowerOff, err
	}
	defer stopReady()

	// Start only after helpers finish. From here one Wait4 authority owns
	// children.
	if err := context.Cause(runCtx); err != nil {
		return PowerOff, err
	}
	stop, usersStopped, err = runGuestShell(runCtx, requests, executable, rootPath, terminal, daemonArgs, guestBridgeArgs, stage, ready, trial)
	return stop, errors.Join(err, context.Cause(runCtx))
}

// bindGuestBridge returns the enter-guestbridge bootstrap arguments when
// SPACEWAVE_GUESTBRIDGE=1 is set and the signed image contains the binary.
func bindGuestBridge(rootPath string) ([]string, error) {
	// Start GuestBridge only when requested by the hypervisor kernel cmdline.
	if os.Getenv("SPACEWAVE_GUESTBRIDGE") != "1" {
		return nil, nil
	}

	// The signed image decides whether this guest carries spacewave-guestbridge.
	if _, err := os.Lstat(filepath.Join(rootPath, guestBridgePath)); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return []string{"enter-guestbridge", rootPath}, nil
}

// bindDaemon binds the daemon's state directory and the card's grant over the
// image's mountpoints, and returns the enter-daemon arguments, or nil when the
// image holds no daemon. The state directory lives on the backing store, not
// in the data Volume the daemon would otherwise have to serve itself.
func bindDaemon(system, data, rootPath string, kernelMounts *[]string) ([]string, error) {
	// The signed image decides whether this Device runs a daemon.
	if _, err := os.Lstat(filepath.Join(rootPath, daemonPath)); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}

	// Keep the daemon's state on the backing store across boots.
	state := filepath.Join(data, "daemon")
	if err := os.MkdirAll(state, 0o700); err != nil {
		return nil, errors.Join(errors.New("daemon state "+state), err)
	}
	if err := bindMount(state, filepath.Join(rootPath, daemonStatePath), false, kernelMounts); err != nil {
		return nil, errors.Join(errors.New("daemon state "+daemonStatePath), err)
	}

	// Give the daemon the controllers that limit its sandboxes.
	if err := mountControlGroups(rootPath, kernelMounts); err != nil {
		return nil, errors.Join(errors.New("cgroup v2 at /sys/fs/cgroup"), err)
	}

	// Lend the grant read-only. An enrolled Device keeps its own
	// completion.
	args := []string{"enter-daemon", rootPath}
	grant := filepath.Join(system, os_image.CardGrant)
	if _, err := os.Stat(grant); errors.Is(err, os.ErrNotExist) {
		return args, nil
	} else if err != nil {
		return nil, err
	}
	if err := bindMount(grant, filepath.Join(rootPath, daemonGrantPath), true, kernelMounts); err != nil {
		return nil, errors.Join(errors.New("daemon grant "+daemonGrantPath), err)
	}
	return append(args, "grant"), nil
}

// mountControlGroups mounts sysfs and cgroup v2 over the image's /sys. An image
// without that mountpoint or a kernel without cgroups still boots, and its
// daemon then reports that it cannot limit sandboxes.
func mountControlGroups(rootPath string, kernelMounts *[]string) error {
	// Mount sysfs, which provides the cgroup mountpoint.
	sys := filepath.Join(rootPath, "sys")
	if _, err := os.Lstat(sys); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	const flags = unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC
	if err := unix.Mount("sysfs", sys, "sysfs", flags, ""); err != nil {
		return err
	}
	*kernelMounts = append(*kernelMounts, sys)

	// Mount cgroup v2 where the kernel supports it.
	path := filepath.Join(sys, "fs/cgroup")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := unix.Mount("cgroup2", path, "cgroup2", flags, ""); err != nil {
		return err
	}
	*kernelMounts = append(*kernelMounts, path)
	return nil
}

// resolverCopy is the initramfs file that holds the DHCP lease bindResolver
// serves as the guest's resolv.conf.
const resolverCopy = "/resolv.conf"

// bindResolver binds a copy of the kernel's DHCP lease over the image's
// resolv.conf when both exist. When writableForWifi is true, the bind stays
// writable so udhcpc on wlan0 updates /etc/resolv.conf inside the chroot.
func bindResolver(rootPath string, writableForWifi bool, kernelMounts *[]string) error {
	// Either file may be absent: an image without networking, or a kernel
	// without IP_PNP.
	target := filepath.Join(rootPath, "etc/resolv.conf")
	if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	lease, err := os.ReadFile("/proc/net/pnp")
	if errors.Is(err, os.ErrNotExist) {
		if !writableForWifi {
			return nil
		}
		lease = []byte("nameserver 1.1.1.1\nnameserver 8.8.8.8\n")
	} else if err != nil {
		return err
	}

	// Init's initramfs holds the copy for the life of the boot.
	mode := os.FileMode(0o444)
	if writableForWifi {
		mode = 0o644
	}
	if err := os.WriteFile(resolverCopy, lease, mode); err != nil { //nolint:gosec // resolverCopy is a constant path
		return err
	}
	return bindMount(resolverCopy, target, !writableForWifi, kernelMounts)
}

// bindMount binds source over target, read-only when asked, and records the
// target for reverse unmount. The target must already exist in the image.
func bindMount(source, target string, readOnly bool, kernelMounts *[]string) error {
	// A bind ignores MS_RDONLY until a remount applies it.
	if err := unix.Mount(source, target, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	*kernelMounts = append(*kernelMounts, target)
	if !readOnly {
		return nil
	}
	return unix.Mount("", target, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID, "")
}
