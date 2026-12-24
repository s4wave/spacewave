package os_build

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
)

// defaultQEMUBinary is the default x86_64 QEMU emulator executable.
const defaultQEMUBinary = "qemu-system-x86_64"

// defaultQEMUMachine matches the clean SkiffOS QEMU board machine profile.
const defaultQEMUMachine = "q35"

// defaultQEMUCPU selects software TCG x86_64 emulation with full ISA features
// and zero /dev/kvm device access.
const defaultQEMUCPU = "max"

// defaultQEMUKernelArgs matches SkiffOS boot-clean.sh serial console arguments.
const defaultQEMUKernelArgs = "root=/dev/ram0 ro net.ifnames=0 console=ttyS0,115200 panic=1"

// defaultQEMUMemoryMB is the default guest memory size in MiB for TCG boot checks.
const defaultQEMUMemoryMB = 3072

// defaultQEMUSMP is the default vCPU count for TCG boot checks.
const defaultQEMUSMP = 2

// defaultQEMUVirtioDiskBytes is the disposable sparse snapshot disk size (4 GiB)
// attached via virtio so SkiffOS early-init completes unmodified without touching
// host devices.
const defaultQEMUVirtioDiskBytes int64 = 4 << 30

// defaultQEMUTimeout bounds a full TCG Linux + SkiffOS early-init + systemd boot check.
const defaultQEMUTimeout = 240 * time.Second

// qemuConsoleDrainTimeout bounds the wait for the rest of the console output
// once QEMU exited, in case another process holds the console open.
const qemuConsoleDrainTimeout = 5 * time.Second

// defaultQEMUKernelSubstring matches the Linux kernel boot banner on ttyS0.
const defaultQEMUKernelSubstring = "Linux version "

// defaultQEMULoginPrompt matches the serial getty login prompt on ttyS0.
const defaultQEMULoginPrompt = "login:"

// defaultQEMULoginUser is the root account enabled on the SkiffOS QEMU board.
const defaultQEMULoginUser = "root"

// defaultQEMUProbeCommand verifies the live kernel release, SkiffOS release,
// userspace shell execution, and triggers a clean guest poweroff.
const defaultQEMUProbeCommand = "uname -a; cat /etc/os-release; echo SPACEWAVE_BOARD_QEMU_USERSPACE_OK; poweroff -f"

// defaultQEMUUserspaceMarker confirms real userspace command execution inside QEMU.
const defaultQEMUUserspaceMarker = "SPACEWAVE_BOARD_QEMU_USERSPACE_OK"

// QEMUBootSpec configures a no-device-access TCG QEMU boot verification against
// unmodified Forge-built kernel and initramfs artifacts.
type QEMUBootSpec struct {
	// QEMUBinary selects the QEMU executable on PATH or absolute path.
	QEMUBinary string
	// Machine selects the QEMU machine type (defaults to "q35").
	Machine string
	// CPU selects the TCG emulated CPU model (defaults to "max"; never uses /dev/kvm).
	CPU string
	// KernelPath is the path to the unmodified Forge-built Linux bzImage.
	KernelPath string
	// InitrdPath is the path to the unmodified Forge-built rootfs cpio archive.
	InitrdPath string
	// KernelArgs overrides the Linux kernel command line.
	KernelArgs string
	// MemoryMB sets guest RAM in MiB (defaults to 3072).
	MemoryMB int
	// SMP sets guest vCPU count (defaults to 2).
	SMP int
	// DisableVirtioDisk omits the disposable 4 GiB sparse snapshot virtio disk
	// (by default enabled so SkiffOS early-init partitions and mounts /dev/vda1).
	DisableVirtioDisk bool
	// Timeout bounds total boot, login, probe, and shutdown duration.
	Timeout time.Duration
	// ExpectedKernelSubstring must appear in the serial log (e.g. "Linux version 7.3.9").
	ExpectedKernelSubstring string
	// LoginPrompt triggers sending LoginUser over ttyS0 (defaults to "login:").
	LoginPrompt string
	// LoginUser is sent after LoginPrompt appears (defaults to "root").
	LoginUser string
	// ProbeCommand is sent after login succeeds to verify real userspace execution.
	ProbeCommand string
	// ExpectedUserspaceMarkers lists substrings that must appear in the serial log.
	ExpectedUserspaceMarkers []string
	// ConsoleLogPath optionally persists the full captured serial log on disk.
	ConsoleLogPath string
}

// Validate checks that KernelPath and InitrdPath exist as regular files.
func (s *QEMUBootSpec) Validate() error {
	// Reject nil specs and verify both kernel and initrd files exist.
	if s == nil {
		return errors.Wrap(ErrInvalidSpec, "qemu boot spec is nil")
	}
	for _, item := range [][2]string{
		{"kernel", s.KernelPath},
		{"initrd", s.InitrdPath},
	} {
		p := strings.TrimSpace(item[1])
		if p == "" {
			return errors.Wrapf(ErrInvalidSpec, "qemu %s path is required", item[0])
		}
		info, err := os.Stat(p)
		if err != nil {
			return errors.Wrapf(ErrInvalidSpec, "stat qemu %s %q: %v", item[0], p, err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return errors.Wrapf(ErrInvalidSpec, "qemu %s %q must be a non-empty regular file", item[0], p)
		}
	}
	return nil
}

// VerifyQEMUBoot launches QEMU in pure software TCG mode (no /dev/kvm, no host
// filesystem or block device mounts, `-nic none`, optional disposable sparse
// snapshot virtio disk + `virtio-rng-pci`) against the unmodified KernelPath
// and InitrdPath, logs into the serial console when LoginPrompt appears,
// executes ProbeCommand, and verifies both kernel and userspace markers.
func VerifyQEMUBoot(ctx context.Context, spec *QEMUBootSpec) (*QEMUBootResult, error) {
	// Validate inputs and locate the QEMU executable on PATH.
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	binName := strings.TrimSpace(spec.QEMUBinary)
	if binName == "" {
		binName = defaultQEMUBinary
	}
	binPath, err := exec.LookPath(binName)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup qemu binary %q", binName)
	}

	// Resolve QEMU machine, CPU, and kernel command-line defaults.
	machine := strings.TrimSpace(spec.Machine)
	if machine == "" {
		machine = defaultQEMUMachine
	}
	cpuModel := strings.TrimSpace(spec.CPU)
	if cpuModel == "" {
		cpuModel = defaultQEMUCPU
	}
	kernelArgs := strings.TrimSpace(spec.KernelArgs)
	if kernelArgs == "" {
		kernelArgs = defaultQEMUKernelArgs
	}

	// Resolve guest memory, vCPU count, and execution timeout defaults.
	memMB := spec.MemoryMB
	if memMB <= 0 {
		memMB = defaultQEMUMemoryMB
	}
	smp := spec.SMP
	if smp <= 0 {
		smp = defaultQEMUSMP
	}
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = defaultQEMUTimeout
	}

	// Resolve serial console kernel banner and login defaults.
	wantKernel := strings.TrimSpace(spec.ExpectedKernelSubstring)
	if wantKernel == "" {
		wantKernel = defaultQEMUKernelSubstring
	}
	loginPrompt := spec.LoginPrompt
	if loginPrompt == "" {
		loginPrompt = defaultQEMULoginPrompt
	}
	loginUser := spec.LoginUser
	if loginUser == "" {
		loginUser = defaultQEMULoginUser
	}

	// Resolve userspace probe command and required output markers.
	probeCmd := spec.ProbeCommand
	if probeCmd == "" {
		probeCmd = defaultQEMUProbeCommand
	}
	wantMarkers := slices.Clone(spec.ExpectedUserspaceMarkers)
	if len(wantMarkers) == 0 {
		wantMarkers = []string{defaultQEMUUserspaceMarker}
	}

	// Build QEMU arguments strictly in TCG mode with zero host device or network mounts.
	args := []string{
		"-machine", machine,
		"-cpu", cpuModel,
		"-m", strconv.Itoa(memMB),
		"-smp", strconv.Itoa(smp),
		"-kernel", spec.KernelPath,
		"-initrd", spec.InitrdPath,
		"-append", kernelArgs,
	}
	if !spec.DisableVirtioDisk {
		diskFile, diskErr := os.CreateTemp("", "sw-qemu-persist-*.raw")
		if diskErr != nil {
			return nil, errors.Wrap(diskErr, "create disposable sparse virtio disk")
		}
		diskPath := diskFile.Name()
		defer func() { _ = os.Remove(diskPath) }()
		if truncErr := diskFile.Truncate(defaultQEMUVirtioDiskBytes); truncErr != nil {
			_ = diskFile.Close()
			return nil, errors.Wrap(truncErr, "size disposable sparse virtio disk")
		}
		if closeErr := diskFile.Close(); closeErr != nil {
			return nil, errors.Wrap(closeErr, "close disposable sparse virtio disk")
		}
		args = append(args, "-drive", "file="+diskPath+",format=raw,if=virtio,snapshot=on")
	}
	args = append(
		args,
		"-device", "virtio-rng-pci",
		"-nic", "none",
		"-display", "none",
		"-serial", "stdio",
		"-monitor", "none",
		"-no-reboot",
	)

	// Configure subprocess pipes for combined serial console output and login input.
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, binPath, args...) //nolint:gosec // validated operator QEMU binary and image paths
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, errors.Wrap(err, "open qemu stdin pipe")
	}
	stdout, consoleOut := io.Pipe()
	cmd.Stdout, cmd.Stderr = consoleOut, consoleOut
	cmd.WaitDelay = qemuConsoleDrainTimeout

	// Start QEMU and initialize serial console tracking state.
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, errors.Wrap(err, "start qemu")
	}
	var (
		logMtx         sync.Mutex
		logBuf         bytes.Buffer
		sawLoginPrompt bool
		sentLogin      bool
		sentProbe      bool
		probeTimer     *time.Timer
	)
	sendProbeOnce := func() {
		// Send the userspace verification command once across timer and prompt triggers.
		logMtx.Lock()
		if sentProbe {
			logMtx.Unlock()
			return
		}
		sentProbe = true
		logMtx.Unlock()
		_, _ = io.WriteString(stdin, probeCmd+"\n")
	}

	// Read streaming serial bytes until EOF and react immediately to prompts.
	readDone := make(chan struct{})
	go func() {
		// Stream output chunks, trigger login on LoginPrompt, and send ProbeCommand.
		defer close(readDone)
		buf := make([]byte, 4096)
		for {
			n, readErr := stdout.Read(buf)
			if n > 0 {
				chunk := string(buf[:n])
				logMtx.Lock()
				_, _ = logBuf.WriteString(chunk)
				current := logBuf.String()
				triggerLogin := !sentLogin && loginPrompt != "" && strings.Contains(current, loginPrompt)
				if triggerLogin {
					sawLoginPrompt = true
					sentLogin = true
				}
				triggerProbeNow := sentLogin && !sentProbe && hasShellPromptAfterLogin(current, loginPrompt)
				logMtx.Unlock()
				if triggerLogin {
					_, _ = io.WriteString(stdin, loginUser+"\n")
					probeTimer = time.AfterFunc(2*time.Second, sendProbeOnce)
				}
				if triggerProbeNow {
					sendProbeOnce()
				}
			}
			if readErr != nil {
				return
			}
		}
	}()

	// Wait for QEMU to exit cleanly (or context timeout). Wait returns after the
	// reader took all of the console output, so its last lines are never lost.
	waitErr := cmd.Wait()
	_ = consoleOut.Close()
	<-readDone
	if probeTimer != nil {
		probeTimer.Stop()
	}
	_ = stdin.Close()
	duration := time.Since(start)

	// Snapshot the serial log and persist it when ConsoleLogPath is configured.
	logMtx.Lock()
	consoleLog := logBuf.String()
	sawLogin := sawLoginPrompt
	logMtx.Unlock()
	if logPath := strings.TrimSpace(spec.ConsoleLogPath); logPath != "" {
		if mkErr := os.MkdirAll(filepath.Dir(logPath), 0o755); mkErr == nil {
			_ = os.WriteFile(logPath, []byte(consoleLog), 0o644)
		}
	}

	// Verify the Linux kernel banner and every required userspace marker.
	kernelBanner := findMatchingLine(consoleLog, wantKernel)
	matched := make([]string, 0, len(wantMarkers))
	var missing []string
	for _, m := range wantMarkers {
		if strings.Contains(consoleLog, m) {
			matched = append(matched, m)
		} else {
			missing = append(missing, m)
		}
	}
	res := &QEMUBootResult{
		KernelBanner:   kernelBanner,
		SawLoginPrompt: sawLogin,
		MatchedMarkers: matched,
		ConsoleLog:     consoleLog,
		Duration:       duration,
		ExitedCleanly:  waitErr == nil,
	}
	if kernelBanner == "" {
		return res, errors.Wrapf(ErrInvalidArtifact, "qemu console log missing kernel banner %q", wantKernel)
	}
	if len(missing) > 0 {
		return res, errors.Wrapf(ErrInvalidArtifact, "qemu console log missing userspace markers %v", missing)
	}
	return res, nil
}

// hasShellPromptAfterLogin reports whether a root shell prompt appeared after
// the serial login prompt in logText.
func hasShellPromptAfterLogin(logText, loginPrompt string) bool {
	idx := strings.LastIndex(logText, loginPrompt)
	if idx < 0 {
		return false
	}
	tail := logText[idx+len(loginPrompt):]
	return strings.Contains(tail, "# ") || strings.Contains(tail, "root@") || strings.Contains(tail, "~ #")
}

// findMatchingLine returns the first trimmed line in text containing substr.
func findMatchingLine(text, substr string) string {
	for line := range strings.Lines(text) {
		if strings.Contains(line, substr) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}
