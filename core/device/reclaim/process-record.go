package device_reclaim

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

// SignalOutcome describes what SignalOwnedProcessGroup did with one record.
type SignalOutcome uint8

const (
	// OutcomeStopped means the verified owned process group exited after signaling.
	OutcomeStopped SignalOutcome = iota + 1
	// OutcomeAlreadyExited means neither the leader nor any group member exists.
	OutcomeAlreadyExited
	// OutcomeReusedPID means the boot ID or leader start time no longer matches,
	// so no signal was sent and the stale record can be dropped.
	OutcomeReusedPID
	// OutcomeOrphanedGroup means the leader exited while other processes remain
	// in its process group; Spacewave never signals an unverified group and
	// reports it to status instead.
	OutcomeOrphanedGroup
	// OutcomeStillRunning means the verified leader still runs, or that its
	// state could not be read.
	OutcomeStillRunning
)

// ProcessRecord proves that a process group was started by Spacewave on a
// specific boot and leader start time.
type ProcessRecord struct {
	// PID is the process group leader's process ID.
	PID int
	// PGID is the owned process group ID, which equals PID.
	PGID int
	// StartTimeTicks is the platform-native start time of PID.
	StartTimeTicks int64
	// BootID identifies the host boot during which PID started.
	BootID string
	// DaemonPID is the Spacewave daemon PID that started the process group.
	DaemonPID int
	// DaemonStartTimeTicks is the platform-native start time of DaemonPID. While
	// that daemon runs, only it may stop the group.
	DaemonStartTimeTicks int64
	// JobKey names the Forge Execution, Sandbox, or host job served by the group.
	JobKey string
	// Owner identifies the subsystem that owns this process group.
	Owner string
	// RecordedAt is the RFC3339Nano UTC timestamp when the record was saved.
	RecordedAt string
}

// NewProcessRecord identifies the live process group that pid leads and the
// calling daemon that started it.
func NewProcessRecord(pid int, owner, jobKey string) (ProcessRecord, error) {
	// Read the identity of the boot, the leader and this daemon.
	bootID, err := CurrentBootID()
	if err != nil {
		return ProcessRecord{}, err
	}
	start, err := ProcessStartTime(pid)
	if err != nil {
		return ProcessRecord{}, errors.Wrap(err, "read process start time")
	}
	daemonStart, err := ProcessStartTime(os.Getpid())
	if err != nil {
		return ProcessRecord{}, errors.Wrap(err, "read daemon start time")
	}

	// Assemble the record.
	return ProcessRecord{
		PID:                  pid,
		PGID:                 pid,
		StartTimeTicks:       start,
		BootID:               bootID,
		DaemonPID:            os.Getpid(),
		DaemonStartTimeTicks: daemonStart,
		JobKey:               jobKey,
		Owner:                owner,
		RecordedAt:           time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

// Validate requires everything that proves whose process group this is. A
// signal to group 1 would reach every process of the user, and a group that PID
// does not lead may be the user's shell.
func (r ProcessRecord) Validate() error {
	switch {
	case r.PID <= 1:
		return errors.Errorf("process record has invalid pid %d", r.PID)
	case r.PGID != r.PID:
		return errors.Errorf("process record group %d is not led by pid %d", r.PGID, r.PID)
	case r.StartTimeTicks <= 0:
		return errors.New("process record has no start time")
	case r.BootID == "":
		return errors.New("process record has no boot id")
	case r.DaemonPID <= 1 || r.DaemonStartTimeTicks <= 0:
		return errors.New("process record does not identify its daemon")
	}
	return nil
}

// MarshalJSON encodes ProcessRecord with fastjson.
func (r ProcessRecord) MarshalJSON() ([]byte, error) {
	// Encode process identity fields (PID, PGID, start time, and boot ID).
	var a fastjson.Arena
	obj := a.NewObject()
	obj.Set("pid", a.NewNumberInt(r.PID))
	obj.Set("pgid", a.NewNumberInt(r.PGID))
	obj.Set("start_time_ticks", a.NewNumberString(strconv.FormatInt(r.StartTimeTicks, 10)))
	obj.Set("boot_id", a.NewString(r.BootID))

	// Encode daemon and job ownership metadata.
	obj.Set("daemon_pid", a.NewNumberInt(r.DaemonPID))
	obj.Set("daemon_start_time_ticks", a.NewNumberString(strconv.FormatInt(r.DaemonStartTimeTicks, 10)))
	obj.Set("job_key", a.NewString(r.JobKey))
	obj.Set("owner", a.NewString(r.Owner))
	obj.Set("recorded_at", a.NewString(r.RecordedAt))
	return append(obj.MarshalTo(nil), '\n'), nil
}

// UnmarshalProcessRecord parses and validates a JSON-encoded ProcessRecord.
func UnmarshalProcessRecord(data []byte) (ProcessRecord, error) {
	// Parse the JSON record.
	var p fastjson.Parser
	val, err := p.ParseBytes(data)
	if err != nil {
		return ProcessRecord{}, errors.Wrap(err, "parse process record")
	}
	rec := ProcessRecord{
		PID:                  val.GetInt("pid"),
		PGID:                 val.GetInt("pgid"),
		StartTimeTicks:       val.GetInt64("start_time_ticks"),
		BootID:               strings.TrimSpace(string(val.GetStringBytes("boot_id"))),
		DaemonPID:            val.GetInt("daemon_pid"),
		DaemonStartTimeTicks: val.GetInt64("daemon_start_time_ticks"),
		JobKey:               strings.TrimSpace(string(val.GetStringBytes("job_key"))),
		Owner:                strings.TrimSpace(string(val.GetStringBytes("owner"))),
		RecordedAt:           strings.TrimSpace(string(val.GetStringBytes("recorded_at"))),
	}

	// Refuse a record that does not prove whose group it names.
	if err := rec.Validate(); err != nil {
		return ProcessRecord{}, err
	}
	return rec, nil
}

// UnaccountedRecord is a saved record whose process group is unknown. Its
// processes may still run.
type UnaccountedRecord struct {
	// Name is the file name of the record.
	Name string
	// Reason says why the record proves nothing.
	Reason string
}

// ReclaimReport summarizes one pass over tracked Spacewave process groups. It
// covers only recorded groups, so an empty report does not show that the
// computer is free.
type ReclaimReport struct {
	// Stopped holds verified process groups that exited.
	Stopped []ProcessRecord
	// DroppedStale holds records whose boot ID or start time no longer matched.
	DroppedStale []ProcessRecord
	// OrphanedGroups holds groups whose leader exited while members remained.
	OrphanedGroups []ProcessRecord
	// StillRunning holds verified groups that run and whose daemon is gone.
	StillRunning []ProcessRecord
	// DaemonOwned holds groups whose daemon still runs. That daemon stops its
	// controllers before its processes, so that no job is marked failed.
	DaemonOwned []ProcessRecord
	// Unaccounted holds records that could not be read or checked.
	Unaccounted []UnaccountedRecord
}
