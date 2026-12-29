package sandbox_kvmqemu

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/pkg/errors"
	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
)

const (
	// ownerRecordFile stores the verified QEMU and daemon process identity inside
	// each runtime directory.
	ownerRecordFile = "qemu.owner.json"
	// ownerRecordSubsystem labels kvm-qemu entries in persisted ProcessRecords.
	ownerRecordSubsystem = "kvm-qemu"
)

// adoptedProcess tracks one recovered QEMU process and its kernel identity so
// signaling never hits a recycled PID.
type adoptedProcess struct {
	// pid is the recovered QEMU process ID.
	pid int
	// bootID is the host boot ID captured when pid was verified.
	bootID string
	// startTimeTicks is pid's kernel start time captured when pid was verified.
	startTimeTicks int64
	// hasIdentity reports whether bootID and startTimeTicks were captured.
	hasIdentity bool
}

// newAdoptedProcess snapshots pid's host boot ID and kernel start time so later
// checks and signals can detect PID reuse.
func newAdoptedProcess(pid int) adoptedProcess {
	// Read the host boot ID and kernel start time for pid.
	proc := adoptedProcess{pid: pid}
	bootID, err := device_reclaim.CurrentBootID()
	if err != nil {
		return proc
	}
	startTime, err := device_reclaim.ProcessStartTime(pid)
	if err != nil {
		return proc
	}

	// Record the captured kernel identity.
	proc.bootID = bootID
	proc.startTimeTicks = startTime
	proc.hasIdentity = true
	return proc
}

// writeOwnerRecord persists the boot ID, start time, PGID, and owning daemon
// identity for pid atomically inside runtimeDir.
func writeOwnerRecord(runtimeDir, runtimeID string, pid int) error {
	// Capture the verified child and daemon kernel identities.
	rec, err := device_reclaim.NewProcessRecord(pid, ownerRecordSubsystem, runtimeID)
	if err != nil {
		return err
	}
	data, err := rec.MarshalJSON()
	if err != nil {
		return errors.Wrap(err, "kvm-qemu: marshal owner record")
	}

	// Write the serialized record to a private temporary file.
	target := filepath.Join(runtimeDir, ownerRecordFile)
	tmp, err := os.CreateTemp(runtimeDir, ownerRecordFile+".tmp-*")
	if err != nil {
		return errors.Wrap(err, "kvm-qemu: create temp owner record")
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return errors.Wrap(err, "kvm-qemu: write owner record")
	}

	// Restrict permissions, close, and atomically rename into place.
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return errors.Wrap(err, "kvm-qemu: chmod owner record")
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return errors.Wrap(err, "kvm-qemu: close owner record")
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return errors.Wrap(err, "kvm-qemu: rename owner record")
	}
	return nil
}

// readOwnerRecord loads and validates the persisted ProcessRecord in runtimeDir.
// It returns false when no valid record is present.
func readOwnerRecord(runtimeDir string) (device_reclaim.ProcessRecord, bool) {
	// Load and validate the persisted owner record JSON.
	data, err := os.ReadFile(filepath.Join(runtimeDir, ownerRecordFile))
	if err != nil {
		return device_reclaim.ProcessRecord{}, false
	}
	rec, err := device_reclaim.UnmarshalProcessRecord(data)
	if err != nil {
		return device_reclaim.ProcessRecord{}, false
	}
	return rec, true
}

// ownerRecordDaemonAlive reports whether the daemon that wrote rec still runs.
// It compares both the host boot ID and the daemon's kernel start time so a
// recycled daemon PID is never mistaken for the original daemon.
func ownerRecordDaemonAlive(rec device_reclaim.ProcessRecord) (bool, error) {
	// Any daemon from an earlier host boot has exited.
	bootID, err := device_reclaim.CurrentBootID()
	if err != nil {
		return false, err
	}
	if bootID != rec.BootID {
		return false, nil
	}

	// Compare the live daemon PID's kernel start time against the record.
	startTime, err := device_reclaim.ProcessStartTime(rec.DaemonPID)
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, errors.Wrap(err, "kvm-qemu: read daemon start time")
	}
	return startTime == rec.DaemonStartTimeTicks, nil
}

// verifyOwnerRecordProcess verifies both kernel process identity (boot ID,
// start time, process group leadership) and command-line ownership (-pidfile)
// before any signal may target rec.PID. A mismatch fails safe as
// OutcomeReusedPID so an unrelated or recycled PID is never signaled.
func verifyOwnerRecordProcess(rec device_reclaim.ProcessRecord, pidFile string) (device_reclaim.SignalOutcome, error) {
	// Require kernel boot ID, leader start time, and PGID leadership to match.
	outcome, err := device_reclaim.InspectOwnedProcessGroup(rec)
	if err != nil || outcome != device_reclaim.OutcomeStillRunning {
		return outcome, err
	}

	// Require /proc/<pid>/cmdline to carry this runtime directory's -pidfile flag.
	if !hasPIDFile(processCommand(rec.PID), pidFile) {
		return device_reclaim.OutcomeReusedPID, nil
	}
	return device_reclaim.OutcomeStillRunning, nil
}

// persistedOrphanRuntimeDirs scans baseDir for persisted qemu.owner.json files
// whose owning daemon has died. Verified live orphans are returned for Stop;
// stale records for exited or mismatched/reused PIDs are removed without
// signaling any process.
func persistedOrphanRuntimeDirs(baseDir string) []string {
	// List runtime directories directly beneath baseDir.
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "." || name == ".." || name != sanitizeName(name) {
			continue
		}
		runtimeDir := filepath.Join(baseDir, name)
		rec, ok := readOwnerRecord(runtimeDir)
		if !ok {
			continue
		}

		// Never disturb a VM whose owning daemon is still alive or unreadable.
		alive, err := ownerRecordDaemonAlive(rec)
		if err != nil || alive {
			continue
		}

		// Queue verified running orphans for Stop; drop stale or mismatched records
		// without sending any signal.
		pidFile := filepath.Join(runtimeDir, "qemu.pid")
		outcome, err := verifyOwnerRecordProcess(rec, pidFile)
		if err != nil {
			continue
		}
		switch outcome {
		case device_reclaim.OutcomeStillRunning:
			dirs = append(dirs, runtimeDir)
		case device_reclaim.OutcomeAlreadyExited, device_reclaim.OutcomeReusedPID:
			_ = os.Remove(filepath.Join(runtimeDir, ownerRecordFile))
			_ = os.Remove(pidFile)
		}
	}
	slices.Sort(dirs)
	return dirs
}
