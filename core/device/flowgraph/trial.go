package device_flowgraph

import (
	"maps"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TrialState names the device-local trial rollback state of one Flowgraph,
// matching TrialRollback.tla.
type TrialState uint8

const (
	// TrialStateAccepted means the Device runs its last confirmed snapshot.
	TrialStateAccepted TrialState = iota
	// TrialStateRunning means the Device runs an unconfirmed trial revision
	// with a local rollback deadline.
	TrialStateRunning
	// TrialStateRolledBack means the trial deadline expired without
	// confirmation and the Device restored its accepted snapshot locally.
	TrialStateRolledBack
)

// graphTrial holds the device-local rollback base and active trial state for one Flowgraph.
type graphTrial struct {
	// state is the current state in TrialRollback.tla.
	state TrialState
	// accepted holds the last confirmed ConfigSet entries for this Flowgraph.
	accepted map[string]config.Config
	// activeTrialID is the currently running or rolled-back trial ID.
	activeTrialID string
	// acceptedRevision is the confirmed revision captured in accepted.
	acceptedRevision uint64
	// deadline is the local rollback deadline of activeTrialID.
	deadline time.Time
	// report holds the rollback report awaiting delivery on reconnect.
	report *TrialRollbackReport
}

// TrialGuard enforces device-local trial rollback across Flowgraphs placed on
// a Device, keeping the last confirmed ConfigSet snapshot so a Device cut off
// from the Space restores its working configuration on its own when the trial
// deadline passes.
type TrialGuard struct {
	// graphs maps Flowgraph object key to its local trial state.
	graphs map[string]*graphTrial
}

// NewTrialGuard constructs an empty TrialGuard.
func NewTrialGuard() *TrialGuard {
	return &TrialGuard{graphs: make(map[string]*graphTrial)}
}

// Evaluate applies TrialRollback.tla for one Flowgraph's compiled entries. It
// returns the effective entries to apply on the Device bus, the next deadline
// to schedule (zero when no trial is pending), and any pending rollback report.
func (g *TrialGuard) Evaluate(
	flowgraphKey string,
	trial *s4wave_flowgraph.FlowgraphTrial,
	compiled map[string]config.Config,
	now time.Time,
) (map[string]config.Config, time.Time, *TrialRollbackReport) {
	// Initialize per-graph state on first observation.
	st := g.graphs[flowgraphKey]
	if st == nil {
		st = &graphTrial{state: TrialStateAccepted}
		g.graphs[flowgraphKey] = st
	}

	// Promote confirmed or non-trial revisions to the accepted base.
	if trial == nil || trial.GetTrialId() == "" || trial.GetConfirmed() {
		st.state = TrialStateAccepted
		st.accepted = cloneConfigMap(compiled)
		st.activeTrialID = ""
		st.deadline = time.Time{}
		st.report = nil
		return st.accepted, time.Time{}, nil
	}

	// Keep the restored accepted base if this trial already rolled back locally.
	trialID := trial.GetTrialId()
	if st.state == TrialStateRolledBack && st.activeTrialID == trialID {
		return cloneConfigMap(st.accepted), time.Time{}, st.report
	}

	// Check whether the trial deadline has expired without confirmation.
	deadline := time.Unix(trial.GetDeadlineUnixSeconds(), 0).UTC()
	if !now.Before(deadline) {
		st.state = TrialStateRolledBack
		st.activeTrialID = trialID
		st.acceptedRevision = trial.GetAcceptedRevision()
		st.deadline = deadline
		st.report = &TrialRollbackReport{
			FlowgraphKey:     flowgraphKey,
			TrialID:          trialID,
			AcceptedRevision: trial.GetAcceptedRevision(),
			RolledBackAt:     now.UTC(),
		}
		return cloneConfigMap(st.accepted), time.Time{}, st.report
	}

	// Apply the trial revision and return its deadline so the Reconciler wakes locally.
	st.state = TrialStateRunning
	st.activeTrialID = trialID
	st.acceptedRevision = trial.GetAcceptedRevision()
	st.deadline = deadline
	st.report = nil
	return cloneConfigMap(compiled), deadline, nil
}

// RollbackExpired restores the last accepted ConfigSet entries locally for any
// running trial whose deadline has passed, without requiring the Space to be
// reachable. It returns the restored entries per rolled-back Flowgraph.
func (g *TrialGuard) RollbackExpired(now time.Time) map[string]map[string]config.Config {
	restored := make(map[string]map[string]config.Config)
	for key, st := range g.graphs {
		if st.state != TrialStateRunning || now.Before(st.deadline) {
			continue
		}
		st.state = TrialStateRolledBack
		st.report = &TrialRollbackReport{
			FlowgraphKey:     key,
			TrialID:          st.activeTrialID,
			AcceptedRevision: st.acceptedRevision,
			RolledBackAt:     now.UTC(),
		}
		restored[key] = cloneConfigMap(st.accepted)
	}
	return restored
}

// PendingReports returns all unacknowledged rollback reports so the Device can
// publish them once it reconnects to the Space.
func (g *TrialGuard) PendingReports() []*TrialRollbackReport {
	var out []*TrialRollbackReport
	for _, st := range g.graphs {
		if st.report != nil && !st.report.Reported {
			out = append(out, st.report)
		}
	}
	return out
}

// MarkReported records that a rollback report was delivered after reconnect.
func (g *TrialGuard) MarkReported(flowgraphKey, trialID string) {
	st := g.graphs[flowgraphKey]
	if st != nil && st.report != nil && st.report.TrialID == trialID {
		st.report.Reported = true
	}
}

// State returns the current local TrialState for flowgraphKey.
func (g *TrialGuard) State(flowgraphKey string) TrialState {
	if st := g.graphs[flowgraphKey]; st != nil {
		return st.state
	}
	return TrialStateAccepted
}

// cloneConfigMap returns a shallow copy of entries so callers cannot mutate the
// stored accepted snapshot.
func cloneConfigMap(entries map[string]config.Config) map[string]config.Config {
	out := make(map[string]config.Config, len(entries))
	maps.Copy(out, entries)
	return out
}
