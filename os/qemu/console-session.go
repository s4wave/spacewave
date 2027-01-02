package os_qemu

import (
	"bufio"
	"context"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	sandbox_kvmqemu "github.com/s4wave/spacewave/forge/sandbox/kvmqemu"
)

// ConsoleSession manages one started QEMU process and its control sockets.
type ConsoleSession struct {
	// info records the session paths, resolved accelerator, and PID.
	info SessionInfo
	// cmd is the running QEMU process handle.
	cmd *exec.Cmd
	// done closes once cmd.Wait returns.
	done chan struct{}
	// waitErr captures the exit error from cmd.Wait.
	waitErr error
}

// EnsureDisposableDisk validates that diskPath is not a physical /dev/* block
// device and creates a sparse raw virtual disk if the file does not exist.
func EnsureDisposableDisk(diskPath string, sizeMiB uint64) error {
	// Reject physical block devices and empty paths.
	clean := filepath.Clean(strings.TrimSpace(diskPath))
	if clean == "" || clean == "." {
		return errors.New("os/qemu: disk path is required")
	}
	if strings.HasPrefix(clean, "/dev/") || clean == "/dev" {
		return errors.Errorf("os/qemu: refusing physical block device %q; use a disposable image file", clean)
	}

	// Keep existing disposable disk files intact so /data persists across reboots.
	if info, err := os.Stat(clean); err == nil {
		if !info.Mode().IsRegular() {
			return errors.Errorf("os/qemu: refusing disk path %q: not a regular file", clean)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return errors.Wrap(err, "os/qemu: stat disk path")
	}

	// Create parent directories and allocate a sparse raw virtual disk file.
	if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return errors.Wrap(err, "os/qemu: create disk parent directory")
	}
	if sizeMiB == 0 {
		sizeMiB = defaultDiskSizeMiB
	}
	if sizeMiB > math.MaxInt64>>20 {
		return errors.Errorf("os/qemu: disk size %d MiB is too large", sizeMiB)
	}
	f, err := os.OpenFile(clean, os.O_CREATE|os.O_RDWR|os.O_EXCL, 0o600)
	if err != nil {
		return errors.Wrap(err, "os/qemu: create disposable disk")
	}
	defer func() { _ = f.Close() }()
	if err := f.Truncate(int64(sizeMiB) << 20); err != nil {
		return errors.Wrap(err, "os/qemu: size disposable disk")
	}
	return nil
}

// BuildSessionArgs validates cfg and builds the deterministic QEMU argv slice
// with a multiplexed Unix serial console socket, persistent serial log, and QMP.
func BuildSessionArgs(cfg *SessionConfig) (string, []string, SessionInfo, error) {
	// Validate required boot inputs and runtime directory.
	if cfg == nil {
		return "", nil, SessionInfo{}, errors.New("os/qemu: session config is required")
	}
	runtimeDir := strings.TrimSpace(cfg.RuntimeDir)
	if runtimeDir == "" {
		return "", nil, SessionInfo{}, errors.New("os/qemu: runtime directory is required")
	}
	kernelPath := strings.TrimSpace(cfg.KernelPath)
	if kernelPath == "" {
		return "", nil, SessionInfo{}, errors.New("os/qemu: kernel path is required")
	}
	diskPath := strings.TrimSpace(cfg.DiskPath)
	if diskPath != "" && strings.HasPrefix(filepath.Clean(diskPath), "/dev/") {
		return "", nil, SessionInfo{}, errors.Errorf("os/qemu: refusing physical block device %q", diskPath)
	}

	// Resolve accelerator and CPU model.
	accel := ResolveAccel(cfg.Accel)
	if cfg.Accel == "" {
		accel = ResolveAccel("auto")
	}
	if accel != "kvm" && accel != "tcg" {
		return "", nil, SessionInfo{}, errors.Errorf("os/qemu: unsupported accelerator %q", accel)
	}
	cpuModel := "host"
	if accel == "tcg" {
		cpuModel = "max"
	}

	// Apply guest resource bounds and derive session control paths.
	memMiB := cfg.MemoryMiB
	if memMiB == 0 {
		memMiB = defaultSessionMemoryMiB
	}
	vcpus := cfg.VCPUs
	if vcpus == 0 {
		vcpus = defaultSessionVCPUs
	}
	qemuPath := strings.TrimSpace(cfg.QemuPath)
	if qemuPath == "" {
		qemuPath = defaultQemuBinary
	}
	info := SessionInfo{
		RuntimeDir:    runtimeDir,
		Accel:         accel,
		ConsoleSocket: filepath.Join(runtimeDir, "console.sock"),
		QMPSocket:     filepath.Join(runtimeDir, "qmp.sock"),
		SerialLog:     filepath.Join(runtimeDir, "serial.log"),
		PIDFile:       filepath.Join(runtimeDir, "qemu.pid"),
	}

	// Assemble kernel command line for either plain SkiffOS or Spacewave OS init.
	appendLine, err := buildSessionKernelCmdline(cfg)
	if err != nil {
		return "", nil, SessionInfo{}, err
	}

	// Expose the serial console on a socket and copy it to the log.
	console := "socket,id=ser0,path=" + sandbox_kvmqemu.QemuOptionValue(info.ConsoleSocket) +
		",server=on,wait=off,logfile=" + sandbox_kvmqemu.QemuOptionValue(info.SerialLog) + ",logappend=on"

	// Build QEMU arguments exposing interactive serial console, log, and QMP.
	args := []string{
		"-no-user-config",
		"-nodefaults",
		"-no-reboot",
		"-display", "none",
		"-machine", "accel=" + accel,
		"-cpu", cpuModel,
		"-smp", strconv.FormatUint(vcpus, 10),
		"-m", strconv.FormatUint(memMiB, 10),
		"-pidfile", info.PIDFile,
		"-qmp", "unix:" + sandbox_kvmqemu.QemuOptionValue(info.QMPSocket) + ",server=on,wait=off",
		"-chardev", console,
		"-serial", "chardev:ser0",
		"-kernel", kernelPath,
		"-append", appendLine,
	}

	// Attach optional initramfs, virtio disks, and user networking.
	if initrd := strings.TrimSpace(cfg.InitramfsPath); initrd != "" {
		args = append(args, "-initrd", initrd)
	}
	if diskPath != "" {
		args = append(args, "-drive", "file="+sandbox_kvmqemu.QemuOptionValue(diskPath)+",format=raw,if=virtio,cache=none")
	}
	if cfgDisk := strings.TrimSpace(cfg.ConfigDiskPath); cfgDisk != "" {
		args = append(args, "-drive", "file="+sandbox_kvmqemu.QemuOptionValue(cfgDisk)+",format=raw,if=virtio,cache=none")
	}
	if cfg.EnableUserNet {
		args = append(args,
			"-netdev", "user,id=net0",
			"-device", "virtio-net-pci,netdev=net0",
		)
	} else {
		args = append(args, "-nic", "none")
	}
	return qemuPath, args, info, nil
}

// buildSessionKernelCmdline constructs the guest kernel command line for cfg.
func buildSessionKernelCmdline(cfg *SessionConfig) (string, error) {
	// Select the base boot profile for SkiffOS or Spacewave OS.
	mode := cfg.BootMode
	if mode == "" {
		mode = BootModeSkiffOS
	}
	appendParts := []string{"console=ttyS0,115200", "panic=-1"}
	switch mode {
	case BootModeSkiffOS:
		appendParts = append(appendParts, "root=/dev/ram0", "rw")
	case BootModeSpacewave:
		appendParts = append(appendParts,
			"rdinit=/init",
			"quiet",
			"GOMAXPROCS=1",
			"SPACEWAVE_OS_MODE=console",
			"SPACEWAVE_OS_STORE=/store/image",
			"SPACEWAVE_OS_DATA=/store/data",
			"SPACEWAVE_OS_TTY=/dev/ttyS0",
		)
		if strings.TrimSpace(cfg.ConfigDiskPath) != "" {
			appendParts = append(appendParts, "SPACEWAVE_OS_CONFIG=/config-store/data")
		}
	default:
		return "", errors.Errorf("os/qemu: unsupported boot mode %q", mode)
	}

	// Append DHCP and caller-supplied kernel arguments.
	if cfg.EnableUserNet {
		appendParts = append(appendParts, "ip=dhcp")
	}
	if extra := strings.TrimSpace(cfg.ExtraKernelArgs); extra != "" {
		appendParts = append(appendParts, extra)
	}
	return strings.Join(appendParts, " "), nil
}

// startReadyTimeout bounds how long StartSession waits for QEMU to publish its
// pidfile and control sockets.
const startReadyTimeout = 30 * time.Second

// StartSession prepares the runtime directory and disposable disk, launches
// QEMU, and returns a ConsoleSession tracking the running VM. It returns once
// QEMU has written its pidfile and opened its console and QMP sockets, so
// InspectSessionDir and AttachSerialSocket work at once. A QEMU that exits
// before that is an error.
func StartSession(ctx context.Context, cfg *SessionConfig) (*ConsoleSession, error) {
	// Validate configuration and create the runtime directory and disk.
	qemuPath, args, info, err := BuildSessionArgs(cfg)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(info.RuntimeDir, 0o755); err != nil {
		return nil, errors.Wrap(err, "os/qemu: create runtime directory")
	}
	if strings.TrimSpace(cfg.DiskPath) != "" {
		if err := EnsureDisposableDisk(cfg.DiskPath, cfg.DiskSizeMiB); err != nil {
			return nil, err
		}
	}

	// Remove a stale pidfile and sockets, whose presence below means this QEMU
	// is ready, and configure the process handle.
	_ = os.Remove(info.PIDFile)
	_ = os.Remove(info.ConsoleSocket)
	_ = os.Remove(info.QMPSocket)
	cmd := exec.CommandContext(ctx, qemuPath, args...)
	if cfg.Detach {
		detachProcess(cmd)
	}
	if cfg.Stderr != nil {
		cmd.Stderr = cfg.Stderr
	} else {
		cmd.Stderr = os.Stderr
	}

	// Start QEMU and begin reaping its exit status in the background.
	if err := cmd.Start(); err != nil {
		return nil, errors.Wrap(err, "os/qemu: start qemu process")
	}
	info.PID = cmd.Process.Pid
	info.Running = true
	sess := &ConsoleSession{
		info: info,
		cmd:  cmd,
		done: make(chan struct{}),
	}
	go func() {
		sess.waitErr = cmd.Wait()
		close(sess.done)
	}()

	// Wait until the session directory describes this process.
	if err := sess.waitReady(ctx); err != nil {
		_ = cmd.Process.Kill()
		<-sess.done
		return nil, err
	}
	return sess, nil
}

// waitReady waits until QEMU has written its pidfile and opened its sockets.
// It fails if QEMU exits first, ctx ends or startReadyTimeout passes.
func (s *ConsoleSession) waitReady(ctx context.Context) error {
	// Recheck the session files on a short tick, since QEMU writes them without
	// notifying its parent.
	deadline := time.NewTimer(startReadyTimeout) //gostyle:timer deadline
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond) //gostyle:timer backoff
	defer tick.Stop()
	for !s.ready() {
		select {
		case <-s.done:
			if s.waitErr != nil {
				return errors.Wrap(s.waitErr, "os/qemu: qemu exited during startup")
			}
			return errors.New("os/qemu: qemu exited during startup")
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.Errorf("os/qemu: qemu did not open its control sockets within %s", startReadyTimeout)
		case <-tick.C:
		}
	}
	return nil
}

// ready reports whether the pidfile names this process and both control
// sockets exist.
func (s *ConsoleSession) ready() bool {
	// Require this process's pidfile, then each control socket.
	info, err := InspectSessionDir(s.info.RuntimeDir)
	if err != nil || info.PID != s.info.PID {
		return false
	}
	for _, path := range []string{s.info.ConsoleSocket, s.info.QMPSocket} {
		if _, err := os.Stat(path); err != nil {
			return false
		}
	}
	return true
}

// Info returns the session's static and runtime metadata.
func (s *ConsoleSession) Info() SessionInfo {
	return s.info
}

// Wait blocks until the QEMU process exits or ctx is canceled.
func (s *ConsoleSession) Wait(ctx context.Context) error {
	select {
	case <-s.done:
		return s.waitErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop gracefully shuts down the QEMU guest via QMP, falling back to SIGTERM
// and SIGKILL if the guest does not exit within timeout.
func (s *ConsoleSession) Stop(ctx context.Context) error {
	return StopSessionDir(ctx, s.info.RuntimeDir)
}

// AttachSerialSocket connects to a running guest's Unix serial console socket
// and bridges bidirectional I/O until EOF or context cancellation.
func AttachSerialSocket(ctx context.Context, sockPath string, stdin io.Reader, stdout io.Writer) error {
	// Dial the QEMU serial chardev socket with context bounds.
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return errors.Wrap(err, "os/qemu: dial serial console socket")
	}
	defer func() { _ = conn.Close() }()

	// Close the connection when ctx cancels so blocked reads unblock promptly.
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	defer close(done)

	// Bridge stdin into the guest serial port in the background.
	if stdin != nil {
		go func() {
			_, _ = io.Copy(conn, stdin)
		}()
	}

	// Copy guest serial output to stdout until EOF or cancellation.
	_, copyErr := io.Copy(stdout, conn)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return copyErr
}

// SendQMPCommand connects to qmpSock, completes QMP capability negotiation,
// and executes one command name such as "system_powerdown" or "quit".
func SendQMPCommand(ctx context.Context, qmpSock, command string) error {
	// Dial QMP with a short bound so dead sockets return quickly.
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", qmpSock)
	if err != nil {
		return errors.Wrap(err, "os/qemu: dial qmp socket")
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	}

	// Read QMP greeting, enable capabilities, and issue the requested command.
	rd := bufio.NewReader(conn)
	if _, err := rd.ReadString('\n'); err != nil {
		return errors.Wrap(err, "os/qemu: read qmp greeting")
	}
	if _, err := io.WriteString(conn, "{\"execute\":\"qmp_capabilities\"}\n"); err != nil {
		return errors.Wrap(err, "os/qemu: write qmp_capabilities")
	}
	if _, err := rd.ReadString('\n'); err != nil {
		return errors.Wrap(err, "os/qemu: read qmp_capabilities response")
	}
	if _, err := io.WriteString(conn, "{\"execute\":\""+command+"\"}\n"); err != nil {
		return errors.Wrap(err, "os/qemu: write qmp command")
	}
	_, _ = rd.ReadString('\n')
	return nil
}

// InspectSessionDir reads the pidfile and serial log metadata for a QEMU session.
func InspectSessionDir(runtimeDir string) (*SessionInfo, error) {
	// Resolve standard paths inside the session directory.
	clean := strings.TrimSpace(runtimeDir)
	if clean == "" {
		return nil, errors.New("os/qemu: runtime directory is required")
	}
	info := &SessionInfo{
		RuntimeDir:    clean,
		ConsoleSocket: filepath.Join(clean, "console.sock"),
		QMPSocket:     filepath.Join(clean, "qmp.sock"),
		SerialLog:     filepath.Join(clean, "serial.log"),
		PIDFile:       filepath.Join(clean, "qemu.pid"),
	}

	// Parse PID and probe liveness via signal 0 when pidfile exists.
	if raw, err := os.ReadFile(info.PIDFile); err == nil {
		if pid, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && pid > 0 {
			info.PID = pid
			info.Running = isPIDAlive(pid)
		}
	}
	if st, err := os.Stat(info.SerialLog); err == nil {
		info.SerialLogBytes = st.Size()
	}
	return info, nil
}

// StopSessionDir stops a running QEMU session via QMP quit, SIGTERM, and SIGKILL.
func StopSessionDir(ctx context.Context, runtimeDir string) error {
	// Inspect session state and return immediately when no live process exists.
	info, err := InspectSessionDir(runtimeDir)
	if err != nil {
		return err
	}
	if !info.Running || info.PID <= 0 {
		return nil
	}

	// Request clean QMP shutdown first, then escalate to SIGTERM and SIGKILL.
	_ = SendQMPCommand(ctx, info.QMPSocket, "quit")
	if waitPIDExit(ctx, info.PID, 3*time.Second) {
		return nil
	}
	_ = terminatePID(info.PID)
	if waitPIDExit(ctx, info.PID, 3*time.Second) {
		return nil
	}
	_ = killPID(info.PID)
	waitPIDExit(ctx, info.PID, 2*time.Second)
	return nil
}

// waitPIDExit waits up to limit for pid to exit using a bounded ticker.
func waitPIDExit(ctx context.Context, pid int, limit time.Duration) bool {
	// Return immediately if the process has already exited.
	if !isPIDAlive(pid) {
		return true
	}

	// Poll process liveness on a short backoff interval until deadline or exit.
	deadline := time.NewTimer(limit) //gostyle:timer deadline
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond) //gostyle:timer backoff
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return !isPIDAlive(pid)
		case <-deadline.C:
			return !isPIDAlive(pid)
		case <-tick.C:
			if !isPIDAlive(pid) {
				return true
			}
		}
	}
}
