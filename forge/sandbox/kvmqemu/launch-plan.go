package sandbox_kvmqemu

import (
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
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

// BuildLaunchPlan validates req against hostCaps and constructs the QEMU argv,
// QMP/pidfile/serial paths, s4fs-kmod or plan9fs mount arguments, strict
// network isolation flags, and GuestBridge endpoint without ever silently
// downgrading isolation.
func BuildLaunchPlan(
	req *forge_sandbox.StartRequest,
	runtimeDir string,
	hostCaps HostCapabilities,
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

	// Resolve QEMU binary path from config, host probe, or default binary name.
	cfg := req.Spec.GetKvmQemu()
	qemuPath := strings.TrimSpace(cfg.GetQemuPath())
	if qemuPath == "" {
		qemuPath = hostCaps.QemuPath
	}
	if qemuPath == "" {
		qemuPath = defaultQemuBinary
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
		if renderNode, encoderPath, ok := detectDBusVAAPI(); ok {
			dbusDisplaySock = filepath.Join(runtimeDir, "display-dbus.sock")
			dbusRenderNode = renderNode
			vaapiEncoderPath = encoderPath
			dbusAudio = detectDBusAudio()
			displayArg = "dbus,addr=unix:path=" + dbusDisplaySock + ",gl=on"
			if dbusAudio {
				displayArg += ",audiodev=snd0"
			}
			gpuDevice = "virtio-gpu-gl-pci,xres=2560,yres=1440"
		} else if renderNode := detectVirglRenderNode(); renderNode != "" {
			displayArg = "egl-headless,rendernode=" + renderNode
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
		"-qmp", "unix:" + qmpSock + ",server=on,wait=off",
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
		args = append(args, "-drive", "file="+disk+",format=raw,if=virtio,cache=none")
	}
	if cfgDisk := strings.TrimSpace(cfg.GetConfigDiskPath()); cfgDisk != "" {
		args = append(args, "-drive", "file="+cfgDisk+",format=raw,if=virtio,cache=none")
	}

	// Wire s4fs-kmod virtio-serial or stock-kernel plan9fs (virtio-9p) mounts.
	if mountTransport == MountTransportPlan9FS {
		if hostRoot := strings.TrimSpace(req.Spec.GetRoot().GetHost().GetHostPath()); hostRoot != "" {
			args = append(args,
				"-fsdev", "local,id=s4fs_root,path="+hostRoot+",security_model=mapped-xattr",
				"-device", "virtio-9p-pci,fsdev=s4fs_root,mount_tag=s4fs_root",
			)
		} else {
			args = append(args,
				"-chardev", "socket,id=plan9_root,path="+plan9Sock+",server=on,wait=off",
				"-device", "virtio-serial-pci",
				"-device", "virtserialport,chardev=plan9_root,name=org.spacewave.plan9fs",
			)
		}
	} else {
		s4fsSock := filepath.Join(runtimeDir, "s4fs.sock")
		args = append(args,
			"-chardev", "socket,id=s4fs_chan,path="+s4fsSock+",server=on,wait=off",
			"-device", "virtio-serial-pci",
			"-device", "virtserialport,chardev=s4fs_chan,name=org.spacewave.s4fs",
		)
	}

	// Attach any host bind mounts via virtio-9p so guests never copy host trees.
	for i, m := range req.Spec.GetMounts() {
		// Refuse a folder this backend cannot serve instead of booting without it.
		if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_UNIXFS {
			return nil, errors.Wrapf(forge_sandbox.ErrCapabilitiesUnmet, "kvm-qemu does not mount UnixFS keys (%s); use s4fs-ns", m.GetTarget())
		}
		if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR {
			return nil, errors.Wrap(forge_sandbox.ErrCapabilitiesUnmet, "kvm-qemu does not mount Git worktrees; use s4fs-ns")
		}
		if m.GetKind() != forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND && m.GetKind() != forge_sandbox.MountKind_MOUNT_KIND_UNKNOWN {
			continue
		}
		if strings.TrimSpace(m.GetSource()) == "" {
			continue
		}
		id := "mount_" + strconv.Itoa(i)
		fsdev := "local,id=" + id + ",path=" + m.GetSource() + ",security_model=mapped-xattr"
		if m.GetReadOnly() {
			fsdev += ",readonly=on"
		}
		args = append(args,
			"-fsdev", fsdev,
			"-device", "virtio-9p-pci,fsdev="+id+",mount_tag="+id,
		)
	}

	// Wire GuestBridge over persistent virtio-vsock (or private Unix socket).
	var bridgeAddr *guestbridge.Address
	if bridgeSock != "" {
		bridgeAddr = &guestbridge.Address{
			Kind:       guestbridge.TransportUnix,
			SocketPath: bridgeSock,
		}
		args = append(args,
			"-chardev", "socket,id=guestbridge,path="+bridgeSock+",server=on,wait=off",
			"-device", "virtserialport,chardev=guestbridge,name=org.spacewave.guestbridge",
		)
	} else {
		cid := cfg.GetVsockCid()
		if cid == 0 {
			cid = deterministicVsockCID(req.RuntimeID)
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

	// Enforce strict network isolation: never attach unrestricted host NAT.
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
		args = append(args, "-nic", "none")
	case forge_sandbox.NetworkMode_NETWORK_MODE_INTERNET:
		// User-mode SLIRP NAT for explicit outbound internet access without inbound ports.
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
// DMA-BUF capture with host VA-API encoding. Tests may override this hook.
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
// accessible /dev/dri/renderD128, dbus-daemon, and spacewave-vaapi-encoder.
func defaultDetectDBusVAAPI() (renderNode, encoderPath string, ok bool) {
	// Allow explicit opt-out for fallback verification.
	if strings.TrimSpace(os.Getenv("SPACEWAVE_DISABLE_DBUS_DISPLAY")) == "1" {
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
	const node = "/dev/dri/renderD128"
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

// detectVirglRenderNode returns /dev/dri/renderD128 when both the host render
// node and QEMU's OpenGL/virgl modules are accessible, enabling hardware-
// accelerated virtio-gpu-gl-pci compositing without falling back to llvmpipe.
func detectVirglRenderNode() string {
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
	const renderNode = "/dev/dri/renderD128"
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

// deterministicVsockCID maps runtimeID to a stable guest CID in [100, 65000].
func deterministicVsockCID(runtimeID string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(runtimeID))
	return 100 + (h.Sum32() % 64900)
}

// sanitizeName converts runtimeID into a safe single path component.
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
	if b.Len() == 0 {
		return "runtime"
	}
	return b.String()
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
