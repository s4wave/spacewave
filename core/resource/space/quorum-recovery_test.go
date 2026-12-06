package resource_space

import (
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// TestQuorumHealthToProto checks the mapping from sobject.QuorumHealthSnapshot
// to the SpaceResourceService RPC message for both degraded and healthy states.
func TestQuorumHealthToProto(t *testing.T) {
	degraded := quorumHealthToProto(&sobject.QuorumHealthSnapshot{
		Control:                 sobject.SOControl_SO_CONTROL_GROUP,
		QuorumUp:                false,
		Degraded:                true,
		LocalWritesEnabled:      true,
		TotalWeight:             2,
		QuorumWeight:            2,
		ReachableWeight:         1,
		HasRecoveryEnvelope:     true,
		RecoveryEnvelopeID:      "env-123",
		SharesNeeded:            2,
		TotalShares:             3,
		UnreachableVoterPeerIDs: []string{"peer-lost"},
	})
	if degraded.GetControl() != s4wave_space.SpaceControl_SpaceControl_GROUP {
		t.Fatalf("control = %v, want GROUP", degraded.GetControl())
	}
	if degraded.GetQuorumUp() || !degraded.GetDegraded() || !degraded.GetLocalWritesEnabled() {
		t.Fatalf("unexpected degraded flags: %+v", degraded)
	}
	if degraded.GetSharesNeeded() != 2 || degraded.GetTotalShares() != 3 || degraded.GetRecoveryEnvelopeId() != "env-123" {
		t.Fatalf("unexpected recovery metadata: %+v", degraded)
	}
	if len(degraded.GetUnreachableVoterPeerIds()) != 1 || degraded.GetUnreachableVoterPeerIds()[0] != "peer-lost" {
		t.Fatalf("unreachable = %v, want [peer-lost]", degraded.GetUnreachableVoterPeerIds())
	}
}
