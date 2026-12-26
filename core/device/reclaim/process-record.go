package device_reclaim

import (
	"strconv"
	"strings"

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
	// OutcomeStillRunning means the verified leader survived the grace window.
	OutcomeStillRunning
)

// ProcessRecord proves that a process group was started by Spacewave on a
// specific boot and leader start time.
type ProcessRecord struct {
	// PID is the process group leader's process ID.
	PID int
	// PGID is the owned process group ID.
	PGID int
	// StartTimeTicks is the platform-native start time of PID.
	StartTimeTicks int64
	// BootID identifies the host boot during which PID started.
	BootID string
	// DaemonPID is the Spacewave daemon PID that started the process group.
	DaemonPID int
	// JobKey names the Forge Execution, Sandbox, or host job served by the group.
	JobKey string
	// Owner identifies the subsystem that owns this process group.
	Owner string
	// RecordedAt is the RFC3339Nano UTC timestamp when the record was saved.
	RecordedAt string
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
	obj.Set("job_key", a.NewString(r.JobKey))
	obj.Set("owner", a.NewString(r.Owner))
	obj.Set("recorded_at", a.NewString(r.RecordedAt))
	return append(obj.MarshalTo(nil), '\n'), nil
}

// UnmarshalProcessRecord parses a JSON-encoded ProcessRecord.
func UnmarshalProcessRecord(data []byte) (ProcessRecord, error) {
	// Parse the JSON record and require positive PID and PGID values.
	var p fastjson.Parser
	val, err := p.ParseBytes(data)
	if err != nil {
		return ProcessRecord{}, errors.Wrap(err, "parse process record")
	}
	rec := ProcessRecord{
		PID:            val.GetInt("pid"),
		PGID:           val.GetInt("pgid"),
		StartTimeTicks: val.GetInt64("start_time_ticks"),
		BootID:         strings.TrimSpace(string(val.GetStringBytes("boot_id"))),
		DaemonPID:      val.GetInt("daemon_pid"),
		JobKey:         strings.TrimSpace(string(val.GetStringBytes("job_key"))),
		Owner:          strings.TrimSpace(string(val.GetStringBytes("owner"))),
		RecordedAt:     strings.TrimSpace(string(val.GetStringBytes("recorded_at"))),
	}
	if rec.PID <= 0 || rec.PGID <= 0 {
		return ProcessRecord{}, errors.New("process record requires positive pid and pgid")
	}
	return rec, nil
}

// ReclaimReport summarizes one pass over tracked Spacewave process groups.
type ReclaimReport struct {
	// Stopped holds verified process groups that exited.
	Stopped []ProcessRecord
	// DroppedStale holds records whose boot ID or start time no longer matched.
	DroppedStale []ProcessRecord
	// OrphanedGroups holds groups whose leader exited while members remained.
	OrphanedGroups []ProcessRecord
	// StillRunning holds verified groups that did not exit within grace.
	StillRunning []ProcessRecord
}

// Free reports whether no tracked process group remains running or unaccounted for.
func (r ReclaimReport) Free() bool {
	return len(r.OrphanedGroups) == 0 && len(r.StillRunning) == 0
}
