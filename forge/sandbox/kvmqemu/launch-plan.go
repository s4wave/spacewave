package sandbox_kvmqemu

import (
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// MountTransport selects how the guest mounts Space UnixFS roots.
type MountTransport string

const (
	// MountTransportS4FS uses Spacewave OS's s4fs-kmod over virtio-serial/vsock.
	MountTransportS4FS MountTransport = "s4fs-kmod"
	// MountTransportPlan9FS uses db/unixfs/plan9fs over virtio-9p for stock
	// Linux kernels.
	MountTransportPlan9FS MountTransport = "plan9fs"
)

// The guest CIDs this backend assigns are [minVsockCID, minVsockCID+vsockCIDCount).
const (
	// minVsockCID is the lowest assigned guest CID, above the reserved ones.
	minVsockCID = 100
	// vsockCIDCount is the number of guest CIDs to assign from.
	vsockCIDCount = 64900
)

// LaunchPlan holds the deterministic QEMU binary, argv, socket paths, and
// mount/bridge wiring constructed for one kvm-qemu sandbox attempt.
type LaunchPlan struct {
	// QemuPath is the QEMU executable path to invoke.
	QemuPath string
	// Args is the exact QEMU argv slice (excluding QemuPath).
	Args []string
	// Accel is the selected accelerator ("kvm" or "tcg").
	Accel string
	// MountTransport records whether this boot uses s4fs-kmod or plan9fs.
	MountTransport MountTransport
	// RuntimeDir is the per-instance directory holding sockets, pidfile, and
	// crash logs.
	RuntimeDir string
	// QMPSocketPath is the QMP Unix domain socket path.
	QMPSocketPath string
	// PIDFilePath is the QEMU pidfile path.
	PIDFilePath string
	// SerialLogPath is the persistent guest serial console log file path.
	SerialLogPath string
	// Plan9SocketPath is the Unix socket serving db/unixfs/plan9fs when
	// MountTransportPlan9FS is active.
	Plan9SocketPath string
	// GuestBridgeAddr is the Host-to-Guest GuestBridge endpoint address.
	GuestBridgeAddr *guestbridge.Address
	// AllowedSpaceID is the single designated Space ID for NETWORK_MODE_SPACE_ONLY.
	AllowedSpaceID string
	// DBusDisplaySocket is the private per-sandbox Unix socket for QEMU
	// -display dbus,gl=on zero-copy DMA-BUF capture when available.
	DBusDisplaySocket string
	// DBusRenderNode is the host DRM render node (/dev/dri/renderD128) used by
	// QEMU virgl and spacewave-vaapi-encoder.
	DBusRenderNode string
	// VAAPIEncoderPath is the host spacewave-vaapi-encoder helper binary path.
	VAAPIEncoderPath string
}

// QemuOptionValue escapes val for use as a value in a QEMU option list, such as
// that of -drive or -chardev, where QEMU reads ",," as one comma of the value.
func QemuOptionValue(val string) string {
	return strings.ReplaceAll(val, ",", ",,")
}

// BuildLaunchPlan validates req against hostCaps and constructs the QEMU argv,
// QMP/pidfile/serial paths, s4fs-kmod or plan9fs mount arguments, strict
// network isolation flags, and GuestBridge endpoint without ever silently
// downgrading isolation.
func BuildLaunchPlan(
	req *forge_sandbox.StartRequest,
	runtimeDir string,
	hostCaps HostCapabilities,
) (*LaunchPlan, error) {
	return buildLaunchPlan(req, runtimeDir, hostCaps, nil)
}

// resolveHostPaths returns a copy of req whose host root and backend host paths
// are the ones hostPaths, the Device's allowlist, resolved them to. It refuses a
// path the Device does not allow, and an executable other than the host's QEMU.
func resolveHostPaths(
	req *forge_sandbox.StartRequest,
	hostPaths *sandbox_mountpolicy.HostPaths,
	hostCaps HostCapabilities,
) (*forge_sandbox.StartRequest, error) {
	// Refuse another executable, which would run on the host without a sandbox.
	if _, err := qemuBinary(req.Spec, hostCaps); err != nil {
		return nil, err
	}

	// List every host path of the spec. QEMU creates the GuestBridge socket.
	type hostPath struct {
		name    string
		value   *string
		resolve func(string, []string) (string, error)
	}
	out := *req
	out.Spec = req.Spec.CloneVT()
	var paths []hostPath
	if root := out.Spec.GetRoot().GetHost(); root != nil {
		paths = append(paths, hostPath{"root", &root.HostPath, hostPaths.Resolve})
	}
	if cfg := out.Spec.GetKvmQemu(); cfg != nil {
		paths = append(paths,
			hostPath{"kernel_path", &cfg.KernelPath, hostPaths.Resolve},
			hostPath{"initramfs_path", &cfg.InitramfsPath, hostPaths.Resolve},
			hostPath{"disk_path", &cfg.DiskPath, hostPaths.Resolve},
			hostPath{"config_disk_path", &cfg.ConfigDiskPath, hostPaths.Resolve},
			hostPath{"guest_bridge_socket", &cfg.GuestBridgeSocket, hostPaths.ResolveNew},
		)
	}

	// Replace each with the path it resolves to, or refuse the whole request.
	for _, p := range paths {
		source := strings.TrimSpace(*p.value)
		if source == "" {
			continue
		}
		resolved, err := p.resolve(source, req.StagedRoots)
		if err != nil {
			return nil, errors.Wrapf(err, "kvm-qemu: %s", p.name)
		}
		*p.value = resolved
	}
	return &out, nil
}

// qemuBinary returns the QEMU executable this host runs. Any writer of a Space
// can write a spec, so a spec may name that executable but never another one.
func qemuBinary(spec *forge_sandbox.SandboxSpec, hostCaps HostCapabilities) (string, error) {
	// Refuse any other executable the spec names.
	requested := strings.TrimSpace(spec.GetKvmQemu().GetQemuPath())
	if requested != "" && requested != hostCaps.QemuPath {
		return "", errors.Wrapf(forge_sandbox.ErrPolicyDenied, "kvm-qemu: qemu_path %q is not this Device's QEMU", requested)
	}

	// Report a host without QEMU.
	if hostCaps.QemuPath == "" {
		return "", errors.Wrapf(forge_sandbox.ErrBackendUnavailable, "kvm-qemu requires %s", defaultQemuBinary)
	}
	return hostCaps.QemuPath, nil
}

// buildLaunchPlan is BuildLaunchPlan with the vsock CIDs that other VMs on this
// host hold.
func buildLaunchPlan(
	req *forge_sandbox.StartRequest,
	runtimeDir string,
	hostCaps HostCapabilities,
	cidsInUse map[uint32]struct{},
) (*LaunchPlan, error) {
	// Validate the request, spec, and desktop host lock before building argv.
	if req == nil || req.Spec == nil {
		return nil, forge_sandbox.ErrSpecRequired
	}
	if err := req.Spec.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.RuntimeID) == "" {
		return nil, errors.New("kvm-qemu: runtime id is required")
	}
	if hostCaps.DesktopLocked {
		return nil, errors.Wrapf(forge_sandbox.ErrPolicyDenied, "desktop host lock active: %s", hostCaps.DesktopLockReason)
	}

	// Take the QEMU executable from the host probe.
	cfg := req.Spec.GetKvmQemu()
	qemuPath, err := qemuBinary(req.Spec, hostCaps)
	if err != nil {
		return nil, err
	}

	// Enforce KVM accelerator and nested KVM requirements without silent downgrade.
	accel := strings.TrimSpace(cfg.GetAccel())
	if accel == "" {
		accel = "kvm"
	}
	if accel != "kvm" && accel != "tcg" {
		return nil, errors.Errorf("kvm-qemu: unsupported accelerator %q (must be kvm or tcg)", accel)
	}
	if accel == "kvm" && !hostCaps.KVMAvailable {
		return nil, errors.Wrapf(forge_sandbox.ErrBackendUnavailable, "kvm-qemu requires accessible %s", defaultKVMDevicePath)
	}
	if req.Spec.GetCapabilities().GetKvmNested() && !hostCaps.NestedKVM {
		return nil, errors.Wrap(forge_sandbox.ErrCapabilitiesUnmet, "host does not support nested KVM")
	}

	// Derive per-instance runtime paths for QMP, pidfile, serial log, and sockets.
	qmpSock := filepath.Join(runtimeDir, "qmp.sock")
	pidFile := filepath.Join(runtimeDir, "qemu.pid")
	serialLog := filepath.Join(runtimeDir, "serial.log")
	plan9Sock := filepath.Join(runtimeDir, "plan9.sock")
	bridgeSock := strings.TrimSpace(cfg.GetGuestBridgeSocket())

	// Select Spacewave OS s4fs-kmod vs stock-kernel plan9fs (virtio-9p) mode.
	mountTransport := MountTransportS4FS
	if cfg.GetUsePlan9Fs() || (req.RootCursor != nil && req.Spec.GetRoot().GetOsRelease() == nil && strings.TrimSpace(cfg.GetInitramfsPath()) == "") {
		mountTransport = MountTransportPlan9FS
	}

	// Compute vCPU count and memory MiB from the reserved Forge capacity.
	vcpus := max(uint64(1), (req.Spec.GetMilliCpu()+999)/1000)
	memMiB := max(uint64(128), req.Spec.GetMemoryBytes()/(1024*1024))
	cpuModel := "host"
	if accel == "tcg" {
		cpuModel = "max"
	}

	// Assemble base QEMU machine, QMP, pidfile, and serial console arguments.
	displayArg := "none"
	gpuDevice := ""
	dbusDisplaySock := ""
	dbusRenderNode := ""
	vaapiEncoderPath := ""
	dbusAudio := false
	if req.Spec.GetCapabilities().GetGuiWayland() {
		if renderNode, encoderPath, ok := detectDBusVAAPI(hostCaps.RenderNode); ok {
			dbusDisplaySock = filepath.Join(runtimeDir, "display-dbus.sock")
			dbusRenderNode = renderNode
			vaapiEncoderPath = encoderPath
			dbusAudio = detectDBusAudio()
			displayArg = "dbus,addr=unix:path=" + QemuOptionValue(dbusDisplaySock) + ",gl=on"
			if dbusAudio {
				displayArg += ",audiodev=snd0"
			}
			gpuDevice = "virtio-gpu-gl-pci,xres=2560,yres=1440"
		} else if renderNode := detectVirglRenderNode(hostCaps.RenderNode); renderNode != "" {
			displayArg = "egl-headless,rendernode=" + QemuOptionValue(renderNode)
			gpuDevice = "virtio-gpu-gl-pci"
		} else {
			gpuDevice = "virtio-gpu-pci"
		}
	}
	args := []string{
		"-no-user-config",
		"-nodefaults",
		"-no-reboot",
		"-display", displayArg,
		"-machine", "accel=" + accel,
		"-cpu", cpuModel,
		"-smp", strconv.FormatUint(vcpus, 10),
		"-m", strconv.FormatUint(memMiB, 10),
		"-pidfile", pidFile,
		"-qmp", "unix:" + QemuOptionValue(qmpSock) + ",server=on,wait=off",
		"-serial", "file:" + serialLog,
	}

	// Attach virtio-gpu-gl-pci (hardware virgl + D-Bus DMA-BUF when available,
	// or egl-headless / virtio-gpu-pci fallback) plus native virtio tablet and
	// keyboard devices when QEMU D-Bus display is active.
	if gpuDevice != "" {
		args = append(args, "-device", gpuDevice)
	}
	if dbusDisplaySock != "" {
		args = append(args,
			"-device", "virtio-tablet-pci",
			"-device", "virtio-keyboard-pci",
		)
		if dbusAudio {
			args = append(args,
				"-audiodev", "dbus,id=snd0",
				"-device", "AC97,audiodev=snd0",
			)
		}
	}

	// Attach kernel, initramfs, and virtio disks when configured.
	if kernel := strings.TrimSpace(cfg.GetKernelPath()); kernel != "" {
		args = append(args, "-kernel", kernel)
		args = append(args, "-append", buildKernelCmdline(req, cfg, mountTransport, dbusDisplaySock != ""))
	}
	if initramfs := strings.TrimSpace(cfg.GetInitramfsPath()); initramfs != "" {
		args = append(args, "-initrd", initramfs)
	}
	if disk := strings.TrimSpace(cfg.GetDiskPath()); disk != "" {
		args = append(args, "-drive", "file="+QemuOptionValue(disk)+",format=raw,if=virtio,cache=none")
	}
	if cfgDisk := strings.TrimSpace(cfg.GetConfigDiskPath()); cfgDisk != "" {
		args = append(args, "-drive", "file="+QemuOptionValue(cfgDisk)+",format=raw,if=virtio,cache=none")
	}

	// Wire s4fs-kmod virtio-serial or stock-kernel plan9fs (virtio-9p) mounts.
	if mountTransport == MountTransportPlan9FS {
		if hostRoot := strings.TrimSpace(req.Spec.GetRoot().GetHost().GetHostPath()); hostRoot != "" {
			args = append(args,
				"-fsdev", "local,id=s4fs_root,path="+QemuOptionValue(hostRoot)+",security_model=mapped-xattr,readonly=on",
				"-device", "virtio-9p-pci,fsdev=s4fs_root,mount_tag=s4fs_root",
			)
		} else {
			args = append(args,
				"-chardev", "socket,id=plan9_root,path="+QemuOptionValue(plan9Sock)+",server=on,wait=off",
				"-device", "virtio-serial-pci",
				"-device", "virtserialport,chardev=plan9_root,name=org.spacewave.plan9fs",
			)
		}
	} else {
		s4fsSock := filepath.Join(runtimeDir, "s4fs.sock")
		args = append(args,
			"-chardev", "socket,id=s4fs_chan,path="+QemuOptionValue(s4fsSock)+",server=on,wait=off",
			"-device", "virtio-serial-pci",
			"-device", "virtserialport,chardev=s4fs_chan,name=org.spacewave.s4fs",
		)
	}

	// Refuse a mount the guest cannot make instead of booting without it.
	if slices.ContainsFunc(req.MountedSpec().GetMounts(), func(m *forge_sandbox.Mount) bool {
		return m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR
	}) {
		return nil, errors.Wrap(forge_sandbox.ErrCapabilitiesUnmet, "kvm-qemu does not mount Git worktrees; use s4fs-ns")
	}

	// Wire GuestBridge over persistent virtio-vsock (or private Unix socket).
	var bridgeAddr *guestbridge.Address
	if bridgeSock != "" {
		bridgeAddr = &guestbridge.Address{
			Kind:       guestbridge.TransportUnix,
			SocketPath: bridgeSock,
		}
		args = append(args,
			"-chardev", "socket,id=guestbridge,path="+QemuOptionValue(bridgeSock)+",server=on,wait=off",
			"-device", "virtserialport,chardev=guestbridge,name=org.spacewave.guestbridge",
		)
	} else {
		cid := cfg.GetVsockCid()
		if cid == 0 {
			cid = chooseVsockCID(req.RuntimeID, cidsInUse)
		}
		bridgeAddr = &guestbridge.Address{
			Kind: guestbridge.TransportVsock,
			CID:  cid,
			Port: guestbridge.DefaultVsockPort,
		}
		args = append(args,
			"-device", "vhost-vsock-pci,guest-cid="+strconv.FormatUint(uint64(cid), 10),
		)
	}

	// Attach only the network the spec asks for.
	allowedSpaceID := strings.TrimSpace(cfg.GetAllowedSpaceId())
	if allowedSpaceID == "" {
		allowedSpaceID = strings.TrimSpace(req.SpaceID)
	}
	switch req.Spec.EffectiveNetworkMode() {
	case forge_sandbox.NetworkMode_NETWORK_MODE_NONE:
		args = append(args, "-nic", "none")
	case forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY:
		// Zero host network interfaces: Space access flows strictly over
		// GuestBridge ForwardSpaceRPC scoped to one designated Space.
		if allowedSpaceID == "" {
			return nil, errors.New("kvm-qemu: allowed_space_id or space_id is required for NETWORK_MODE_SPACE_ONLY")
		}
		args = append(args, "-nic", "none")
	case forge_sandbox.NetworkMode_NETWORK_MODE_INTERNET:
		// User-mode NAT accepts no inbound ports, but it reaches the host's
		// loopback, so CheckHostAccess requires the operator's host network.
		args = append(args,
			"-netdev", "user,id=net0",
			"-device", "virtio-net-pci,netdev=net0",
		)
	default:
		return nil, errors.Wrapf(forge_sandbox.ErrNetworkModeUnsupported, "kvm-qemu does not support %s", req.Spec.EffectiveNetworkMode().String())
	}

	return &LaunchPlan{
		QemuPath:          qemuPath,
		Args:              args,
		Accel:             accel,
		MountTransport:    mountTransport,
		RuntimeDir:        runtimeDir,
		QMPSocketPath:     qmpSock,
		PIDFilePath:       pidFile,
		SerialLogPath:     serialLog,
		Plan9SocketPath:   plan9Sock,
		GuestBridgeAddr:   bridgeAddr,
		AllowedSpaceID:    allowedSpaceID,
		DBusDisplaySocket: dbusDisplaySock,
		DBusRenderNode:    dbusRenderNode,
		VAAPIEncoderPath:  vaapiEncoderPath,
	}, nil
}

// detectDBusVAAPI reports whether the host supports zero-copy QEMU D-Bus
// DMA-BUF capture with host VA-API encoding on the given render node, and never
// does without one. Tests may override this hook.
var detectDBusVAAPI = defaultDetectDBusVAAPI

// detectDBusAudio reports whether the host QEMU installation includes
// audio-dbus.so for low-latency D-Bus audio streaming. Tests may override it.
var detectDBusAudio = defaultDetectDBusAudio

// defaultDetectDBusAudio checks for QEMU's audio-dbus.so module.
func defaultDetectDBusAudio() bool {
	if strings.TrimSpace(os.Getenv("SPACEWAVE_DISABLE_DBUS_AUDIO")) == "1" {
		return false
	}
	for _, dir := range []string{"/usr/lib/x86_64-linux-gnu/qemu", "/usr/lib/aarch64-linux-gnu/qemu", "/usr/lib/qemu"} {
		if _, err := os.Stat(filepath.Join(dir, "audio-dbus.so")); err == nil {
			return true
		}
	}
	return false
}

// defaultDetectDBusVAAPI checks for QEMU ui-dbus.so + hw-display-virtio-gpu-gl.so,
// accessible render node, dbus-daemon, and spacewave-vaapi-encoder.
func defaultDetectDBusVAAPI(node string) (renderNode, encoderPath string, ok bool) {
	// Require a render node, and allow explicit opt-out for fallback
	// verification.
	if node == "" || strings.TrimSpace(os.Getenv("SPACEWAVE_DISABLE_DBUS_DISPLAY")) == "1" {
		return "", "", false
	}

	// Require QEMU's ui-dbus.so and hw-display-virtio-gpu-gl.so modules.
	glModDirs := []string{"/usr/lib/x86_64-linux-gnu/qemu", "/usr/lib/aarch64-linux-gnu/qemu", "/usr/lib/qemu"}
	hasModules := false
	for _, dir := range glModDirs {
		_, errGL := os.Stat(filepath.Join(dir, "hw-display-virtio-gpu-gl.so"))
		_, errDBus := os.Stat(filepath.Join(dir, "ui-dbus.so"))
		if errGL == nil && errDBus == nil {
			hasModules = true
			break
		}
	}
	if !hasModules {
		return "", "", false
	}

	// Require dbus-daemon and the host DRM render node.
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		return "", "", false
	}
	f, err := os.OpenFile(node, os.O_RDWR, 0)
	if err != nil {
		return "", "", false
	}
	_ = f.Close()

	// Locate spacewave-vaapi-encoder via env, sibling binary, or PATH.
	encoder := findVAAPIEncoderBinary()
	if encoder == "" {
		return "", "", false
	}
	return node, encoder, true
}

// findVAAPIEncoderBinary locates the standalone Linux VA-API encoder helper.
func findVAAPIEncoderBinary() string {
	if envPath := strings.TrimSpace(os.Getenv("SPACEWAVE_VAAPI_ENCODER_PATH")); envPath != "" {
		if info, err := os.Stat(envPath); err == nil && !info.IsDir() { //nolint:gosec // operator-configured encoder binary override
			return envPath
		}
	}
	if exe, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(exe), "spacewave-vaapi-encoder")
		if info, err := os.Stat(sibling); err == nil && !info.IsDir() {
			return sibling
		}
	}
	if p, err := exec.LookPath("spacewave-vaapi-encoder"); err == nil {
		return p
	}
	return ""
}

// detectVirglRenderNode returns renderNode when both it and QEMU's OpenGL/virgl
// modules are accessible, enabling hardware-accelerated virtio-gpu-gl-pci
// compositing without falling back to llvmpipe. It returns an empty string for
// an empty renderNode.
func detectVirglRenderNode(renderNode string) string {
	// Require a render node to check.
	if renderNode == "" {
		return ""
	}

	// Require both QEMU's virtio-gpu-gl and egl-headless modules.
	glModDirs := []string{"/usr/lib/x86_64-linux-gnu/qemu", "/usr/lib/aarch64-linux-gnu/qemu", "/usr/lib/qemu"}
	hasModules := false
	for _, dir := range glModDirs {
		_, errGL := os.Stat(filepath.Join(dir, "hw-display-virtio-gpu-gl.so"))
		_, errEGL := os.Stat(filepath.Join(dir, "ui-egl-headless.so"))
		if errGL == nil && errEGL == nil {
			hasModules = true
			break
		}
	}
	if !hasModules {
		return ""
	}

	// Verify the host DRM render node can be opened read-write by this user.
	f, err := os.OpenFile(renderNode, os.O_RDWR, 0)
	if err != nil {
		return ""
	}
	_ = f.Close()
	return renderNode
}

// buildKernelCmdline constructs the Spacewave OS or stock Linux kernel command
// line without leaking host environment secrets.
func buildKernelCmdline(
	req *forge_sandbox.StartRequest,
	cfg *forge_sandbox.KvmQemuBackendConfig,
	mountTransport MountTransport,
	dbusDisplay bool,
) string {
	// Assemble base console, root mount transport, graphical profile, and extra args.
	parts := []string{
		"console=ttyS0,115200",
		"panic=-1",
		"quiet",
	}
	if mountTransport == MountTransportS4FS {
		parts = append(parts,
			"rdinit=/init",
			"SPACEWAVE_OS_MODE=console",
			"SPACEWAVE_OS_STORE=/store/image",
			"SPACEWAVE_OS_DATA=/store/data",
			"SPACEWAVE_OS_TTY=/dev/ttyS0",
			"SPACEWAVE_GUESTBRIDGE=1",
		)
		if strings.TrimSpace(cfg.GetConfigDiskPath()) != "" {
			parts = append(parts, "SPACEWAVE_OS_CONFIG=/config-store/data")
		}
	} else {
		parts = append(parts,
			"root=s4fs_root",
			"rootfstype=9p",
			"rootflags=trans=virtio,version=9p2000.L",
			"SPACEWAVE_GUESTBRIDGE=1",
		)
	}
	if req.Spec.GetCapabilities().GetGuiWayland() {
		parts = append(parts, "SPACEWAVE_GRAPHICAL_PROFILE=headless-wayland")
		if dbusDisplay {
			parts = append(parts, "SPACEWAVE_DISPLAY_MODE=drm-dbus")
		}
	}
	if extra := strings.TrimSpace(cfg.GetExtraKernelArgs()); extra != "" {
		parts = append(parts, extra)
	}
	return strings.Join(parts, " ")
}

// chooseVsockCID returns the guest CID for runtimeID. It is stable for an ID, and
// moves on from a CID another VM holds, which would keep this VM from starting.
func chooseVsockCID(runtimeID string, inUse map[uint32]struct{}) uint32 {
	cid := deterministicVsockCID(runtimeID)
	for range vsockCIDCount {
		if _, taken := inUse[cid]; !taken {
			break
		}
		cid = minVsockCID + (cid-minVsockCID+1)%vsockCIDCount
	}
	return cid
}

// deterministicVsockCID maps runtimeID to a stable guest CID in [100, 65000].
func deterministicVsockCID(runtimeID string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(runtimeID))
	return minVsockCID + (h.Sum32() % vsockCIDCount)
}

// sanitizeName converts runtimeID into a safe single path component. It never
// returns a name that means the directory itself or its parent.
func sanitizeName(runtimeID string) string {
	// Replace any non-filename rune with an underscore.
	var b strings.Builder
	b.Grow(len(runtimeID))
	for _, r := range runtimeID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}

	// Replace the names that are not a directory of their own.
	switch name := b.String(); name {
	case "", ".", "..":
		return "runtime"
	default:
		return name
	}
}

// ensureRuntimeDir creates the per-instance runtime directory with owner-only
// permissions.
func ensureRuntimeDir(baseDir, runtimeID string) (string, error) {
	dir := filepath.Join(baseDir, sanitizeName(runtimeID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", errors.Wrap(err, "kvm-qemu: create runtime dir")
	}
	return dir, nil
}
