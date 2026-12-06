package device_flowgraph

import (
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestTrialGuardRollsBackLocallyWhenDeadlineExpires verifies that a Device
// running an unconfirmed trial restores its accepted base locally when the
// deadline passes (even while cut off from the Space) and reports the rollback
// on reconnect.
func TestTrialGuardRollsBackLocallyWhenDeadlineExpires(t *testing.T) {
	// Establish an accepted baseline configuration.
	guard := NewTrialGuard()
	t0 := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	baseEntries := map[string]config.Config{"flowgraph/net/base/0": nil}
	eff, next, report := guard.Evaluate("flowgraph/net", nil, baseEntries, t0)
	if len(eff) != 1 || !next.IsZero() || report != nil {
		t.Fatalf("baseline Evaluate = (%d entries, %v, %v)", len(eff), next, report)
	}

	// Apply an unconfirmed trial revision with a 30s deadline.
	deadline := t0.Add(30 * time.Second)
	trial := &s4wave_flowgraph.FlowgraphTrial{
		TrialId:             "trial-2",
		AcceptedRevision:    1,
		DeadlineUnixSeconds: deadline.Unix(),
		Confirmed:           false,
	}
	trialEntries := map[string]config.Config{"flowgraph/net/broken/0": nil}
	eff, next, report = guard.Evaluate("flowgraph/net", trial, trialEntries, t0.Add(5*time.Second))
	if _, ok := eff["flowgraph/net/broken/0"]; !ok || !next.Equal(deadline) || report != nil {
		t.Fatalf("trial Evaluate = (%v, %v, %v)", eff, next, report)
	}
	if guard.State("flowgraph/net") != TrialStateRunning {
		t.Fatalf("state = %v, want TrialStateRunning", guard.State("flowgraph/net"))
	}

	// Simulate a partition: the deadline passes without reaching the Space.
	restored := guard.RollbackExpired(deadline.Add(time.Second))
	if _, ok := restored["flowgraph/net"]["flowgraph/net/base/0"]; !ok {
		t.Fatalf("RollbackExpired did not restore accepted base: %v", restored)
	}
	if guard.State("flowgraph/net") != TrialStateRolledBack {
		t.Fatalf("state after rollback = %v, want TrialStateRolledBack", guard.State("flowgraph/net"))
	}

	// On reconnect, the pending rollback report is present and can be acknowledged.
	pending := guard.PendingReports()
	if len(pending) != 1 || pending[0].TrialID != "trial-2" || pending[0].AcceptedRevision != 1 {
		t.Fatalf("PendingReports = %v", pending)
	}
	guard.MarkReported("flowgraph/net", "trial-2")
	if len(guard.PendingReports()) != 0 {
		t.Fatalf("expected 0 pending reports after MarkReported")
	}
}

// TestTrialGuardConfirmsBeforeDeadlineAndNeverRollsBack verifies that a trial
// confirmed before its deadline promotes to the accepted base and does not roll
// back once the old deadline passes.
func TestTrialGuardConfirmsBeforeDeadlineAndNeverRollsBack(t *testing.T) {
	// Establish baseline, then enter trial revision.
	guard := NewTrialGuard()
	t0 := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	deadline := t0.Add(30 * time.Second)
	guard.Evaluate("flowgraph/net", nil, map[string]config.Config{"base": nil}, t0)
	trial := &s4wave_flowgraph.FlowgraphTrial{
		TrialId:             "trial-2",
		AcceptedRevision:    1,
		DeadlineUnixSeconds: deadline.Unix(),
		Confirmed:           false,
	}
	guard.Evaluate("flowgraph/net", trial, map[string]config.Config{"v2": nil}, t0.Add(5*time.Second))

	// Confirm the trial before the deadline.
	confirmed := trial.CloneVT()
	confirmed.Confirmed = true
	eff, next, report := guard.Evaluate("flowgraph/net", confirmed, map[string]config.Config{"v2": nil}, t0.Add(10*time.Second))
	if _, ok := eff["v2"]; !ok || !next.IsZero() || report != nil {
		t.Fatalf("confirmed Evaluate = (%v, %v, %v)", eff, next, report)
	}

	// Passing the old deadline triggers no rollback.
	if restored := guard.RollbackExpired(deadline.Add(time.Minute)); len(restored) != 0 {
		t.Fatalf("confirmed trial rolled back: %v", restored)
	}
	if guard.State("flowgraph/net") != TrialStateAccepted {
		t.Fatalf("state = %v, want TrialStateAccepted", guard.State("flowgraph/net"))
	}
}
