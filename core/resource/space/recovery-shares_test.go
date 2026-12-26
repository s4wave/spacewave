package resource_space

import (
	"context"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/resource/space/sharingstate"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// recoverySpace is a Space whose shared object answers only recovery calls.
type recoverySpace struct {
	space.SpaceSharedObjectBody
	// so is the shared object the Space returns.
	so sobject.SharedObject
}

// GetSharedObject returns the shared object.
func (s *recoverySpace) GetSharedObject() sobject.SharedObject {
	return s.so
}

// recoveryObject answers recovery calls with fixed results.
type recoveryObject struct {
	sobject.SharedObject
	sobject.QuorumRecoveryHost
	// accepted and err are what ConfirmRecoveryShares returns.
	accepted bool
	err      error
	// confirmed records the shares ConfirmRecoveryShares received.
	confirmed []string
}

// CreateRecoveryShares returns a real envelope and its shares.
func (o *recoveryObject) CreateRecoveryShares(context.Context) (*sobject.SOQuorumRecoveryEnvelope, []string, error) {
	return sobject.BuildSOQuorumRecoveryEnvelope("space", sobject.DefaultQuorumRecoveryThreshold, sobject.DefaultQuorumRecoveryTotalShares)
}

// ConfirmRecoveryShares records the shares and returns the fixed result.
func (o *recoveryObject) ConfirmRecoveryShares(_ context.Context, _ *sobject.SOQuorumRecoveryEnvelope, shares []string) (bool, error) {
	o.confirmed = shares
	return o.accepted, o.err
}

// TestRecoverySharesRPC checks how the Space resource reports created shares
// and each outcome of confirming them.
func TestRecoverySharesRPC(t *testing.T) {
	// Creating shares returns them with the envelope to confirm.
	so := &recoveryObject{}
	r := &SpaceResource{space: &recoverySpace{so: so}}
	created, err := r.CreateRecoveryShares(t.Context(), &s4wave_space.CreateRecoverySharesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(created.GetShares()) != 3 || created.GetSharesNeeded() != 2 || created.GetEnvelope().GetSharesHandedOut() {
		t.Fatalf("got %d shares, %d needed", len(created.GetShares()), created.GetSharesNeeded())
	}

	// Refused shares, accepted shares, shares waiting for the group and a
	// failure all read apart.
	failure := errors.New("offline")
	for _, tc := range []struct {
		name     string
		accepted bool
		err      error
		want     *s4wave_space.ConfirmRecoverySharesResponse
	}{
		{"refused", false, nil, &s4wave_space.ConfirmRecoverySharesResponse{}},
		{"accepted", true, nil, &s4wave_space.ConfirmRecoverySharesResponse{Accepted: true}},
		{"awaiting the group", false, sobject.ErrAwaitingGroup, &s4wave_space.ConfirmRecoverySharesResponse{Accepted: true, AwaitingGroup: true}},
		{"failed", false, failure, nil},
	} {
		so.accepted, so.err = tc.accepted, tc.err
		got, err := r.ConfirmRecoveryShares(t.Context(), &s4wave_space.ConfirmRecoverySharesRequest{
			Envelope: created.GetEnvelope(),
			Shares:   created.GetShares()[:2],
		})
		if !got.EqualVT(tc.want) || tc.want == nil && !errors.Is(err, failure) || tc.want != nil && err != nil {
			t.Errorf("%s: got %v, %v", tc.name, got, err)
		}
		if len(so.confirmed) != 2 {
			t.Errorf("%s: the shared object received %d shares", tc.name, len(so.confirmed))
		}
	}

	// A shared object without recovery refuses both.
	r = &SpaceResource{space: &recoverySpace{}}
	if _, err := r.CreateRecoveryShares(t.Context(), nil); err == nil {
		t.Error("a Space without recovery created shares")
	}
	if _, err := r.ConfirmRecoveryShares(t.Context(), nil); err == nil {
		t.Error("a Space without recovery confirmed shares")
	}
}

// TestSharingGroupChangeReplacesRecovery checks that voters see which waiting
// change replaces the recovery shares.
func TestSharingGroupChangeReplacesRecovery(t *testing.T) {
	// The Space holds one envelope.
	held := &sobject.SOQuorumRecoveryEnvelope{EnvelopeId: "held"}
	state := &sharingstate.SharingState{Recovery: held}
	for _, tc := range []struct {
		recovery *sobject.SOQuorumRecoveryEnvelope
		want     bool
	}{
		{held.CloneVT(), false},
		{&sobject.SOQuorumRecoveryEnvelope{EnvelopeId: "held", SharesHandedOut: true}, true},
		{nil, true},
	} {
		// Each agreed change carries its own.
		change := sharingGroupChange(state, &sobject.ControlAgreement{Change: &sobject.SOConfigChange{
			Config: &sobject.SharedObjectConfig{QuorumRecovery: tc.recovery},
		}}, nil)
		if change.GetReplacesRecovery() != tc.want {
			t.Errorf("recovery %v: replaces %v, want %v", tc.recovery, change.GetReplacesRecovery(), tc.want)
		}
	}
}
