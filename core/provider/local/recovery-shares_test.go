package provider_local

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
)

// TestRecoverySharesSurviveRemount checks that a new local Space claims no
// recovery, and that confirmed shares are stored, read back after a remount,
// and recover the Space.
func TestRecoverySharesSurviveRemount(t *testing.T) {
	// Create a Space, which holds no envelope.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	_, _, a, _, release := setupProviderAndSessionInternal(ctx, t)
	defer release()
	ref := createTestSharedObject(ctx, t, a, "recovery-shares")
	health := func(so *SharedObject) *sobject.QuorumHealthSnapshot {
		t.Helper()
		state, err := so.soHost.GetHostState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return sobject.EvaluateQuorumHealth(state, nil, so.GetPeerID().String())
	}
	so, rel := mountTestSharedObject(ctx, t, a, ref)
	if snap := health(so); snap.HasRecoveryEnvelope || snap.SharesHandedOut {
		t.Fatalf("a new Space claims recovery: %+v", snap)
	}

	// Creating shares changes nothing. Confirming them does.
	env, shares, err := so.CreateRecoveryShares(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap := health(so); snap.HasRecoveryEnvelope {
		t.Fatal("creating shares changed the Space")
	}
	if accepted, err := so.ConfirmRecoveryShares(ctx, env, shares[:2]); err != nil || !accepted {
		t.Fatalf("confirm: accepted %v, %v", accepted, err)
	}
	rel()

	// A fresh mount reads the handout, and the shares recover the Space.
	so, rel = mountTestSharedObject(ctx, t, a, ref)
	defer rel()
	if snap := health(so); !snap.SharesHandedOut || snap.RecoveryEnvelopeID != env.GetEnvelopeId() {
		t.Fatalf("after a remount: %+v", snap)
	}
	res, err := so.ExecuteQuorumRecovery(ctx, shares[1:], nil, sobject.SOControl_SO_CONTROL_OWNER)
	if err != nil || !res.Recovered {
		t.Fatalf("recovery: %+v, %v", res, err)
	}
}
