package s4wave_org

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

// errOrgStorage is a read failure of the World under an org operation.
var errOrgStorage = errors.New("org storage unavailable")

// getObjectFailWorld is a WorldState whose object lookups fail to read.
type getObjectFailWorld struct {
	world.WorldState
}

// GetObject fails as a storage read does.
func (getObjectFailWorld) GetObject(context.Context, string) (world.ObjectState, bool, error) {
	return nil, false, errOrgStorage
}

// TestUpdateOrgOpApplyWorldOpRefusals pins that the World operation reports a
// refusal of the organization state as a *world.OpRefusedError with sysErr
// false, and a failed read as a plain system error.
func TestUpdateOrgOpApplyWorldOpRefusals(t *testing.T) {
	// Seed an organization with no members, invites or children.
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	objKey := "org/refusals"
	ws := setupOrgWatchWorld(t, ctx, objKey, &OrgState{DisplayName: "org"})

	// Each refusal of the state is a typed refusal that does not wait.
	for name, body := range map[string]isUpdateOrgOp_Body{
		"member required":      &UpdateOrgOp_AddMember{AddMember: &AddOrgMember{}},
		"member not found":     &UpdateOrgOp_RemoveMember{RemoveMember: &RemoveOrgMember{AccountId: "missing"}},
		"invite not found":     &UpdateOrgOp_RevokeInvite{RevokeInvite: &RevokeOrgInviteOp{InviteId: "missing"}},
		"invite type required": &UpdateOrgOp_CreateInvite{CreateInvite: &CreateOrgInviteOp{}},
		"unknown update body":  nil,
	} {
		sysErr, err := (&UpdateOrgOp{OrgObjectKey: objKey, Body: body}).ApplyWorldOp(ctx, nil, ws, "")
		if sysErr || !world.IsOpRefusedError(err) {
			t.Fatalf("%s: sysErr=%v err=%v, want typed refusal", name, sysErr, err)
		}
	}

	// A missing org object is a typed refusal.
	body := &UpdateOrgOp_RemoveMember{RemoveMember: &RemoveOrgMember{AccountId: "missing"}}
	missing := &UpdateOrgOp{OrgObjectKey: "org/missing", Body: body}
	sysErr, err := missing.ApplyWorldOp(ctx, nil, ws, "")
	if sysErr || !world.IsOpRefusedError(err) {
		t.Fatalf("missing org: sysErr=%v err=%v, want typed refusal", sysErr, err)
	}

	// A failed object lookup is a system error that waits, not a refusal.
	op := &UpdateOrgOp{OrgObjectKey: objKey, Body: body}
	sysErr, err = op.ApplyWorldOp(ctx, nil, getObjectFailWorld{ws}, "")
	if !sysErr || !errors.Is(err, errOrgStorage) || world.IsOpRefusedError(err) {
		t.Fatalf("storage failure: sysErr=%v err=%v, want untyped system error", sysErr, err)
	}
}

// TestDeleteOrgOpApplyWorldOpRefusals pins the delete operation's refusals and
// that a failed read is not one.
func TestDeleteOrgOpApplyWorldOpRefusals(t *testing.T) {
	// Seed an organization that still has a child shared object.
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	objKey := "org/delete-refusals"
	ws := setupOrgWatchWorld(t, ctx, objKey, &OrgState{
		ChildSharedObjects: []*OrgChildRef{{SharedObjectId: "child"}},
	})

	// Deleting an organization with children is a typed refusal.
	op := &DeleteOrganizationOp{OrgObjectKey: objKey}
	sysErr, err := op.ApplyWorldOp(ctx, nil, ws, "")
	if sysErr || !world.IsOpRefusedError(err) {
		t.Fatalf("delete with children: sysErr=%v err=%v, want typed refusal", sysErr, err)
	}

	// A failed object lookup is a system error that waits, not a refusal.
	sysErr, err = op.ApplyWorldOp(ctx, nil, getObjectFailWorld{ws}, "")
	if !sysErr || !errors.Is(err, errOrgStorage) || world.IsOpRefusedError(err) {
		t.Fatalf("storage failure: sysErr=%v err=%v, want untyped system error", sysErr, err)
	}
}

// TestJoinViaInviteDecidesFromTheOperation checks that a join is judged at its
// own timestamp, so a replica that replays it after the invite expired decides
// as the first one did.
func TestJoinViaInviteDecidesFromTheOperation(t *testing.T) {
	// Seed an organization whose invite expired long before this replay.
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	const objKey = "org/join-replay"
	expires := time.Unix(1700000000, 0)
	ws := setupOrgWatchWorld(t, ctx, objKey, &OrgState{
		Invites: []*OrgInvite{{Id: "invite", Token: "token", ExpiresAt: timestamppb.New(expires)}},
	})
	join := func(account string, at *timestamppb.Timestamp) (bool, error) {
		op := &UpdateOrgOp{OrgObjectKey: objKey, Body: &UpdateOrgOp_JoinViaInvite{
			JoinViaInvite: &JoinOrgViaInviteOp{Token: "token", AccountId: account, Timestamp: at},
		}}
		return op.ApplyWorldOp(ctx, nil, ws, "")
	}

	// A join made before the expiry stands whenever it is applied.
	if _, err := join("early", timestamppb.New(expires.Add(-time.Hour))); err != nil {
		t.Fatalf("join before the expiry: %v", err)
	}

	// A join made after it, or with no time, is refused on every replica.
	for name, at := range map[string]*timestamppb.Timestamp{"late": timestamppb.New(expires.Add(time.Hour)), "no time": nil} {
		sysErr, err := join(name, at)
		if sysErr || !world.IsOpRefusedError(err) {
			t.Fatalf("%s: sysErr=%v err=%v, want typed refusal", name, sysErr, err)
		}
	}
}

// TestCreateInviteUsesOperationTime checks that two replicas that apply one
// invite give it the same ID.
func TestCreateInviteUsesOperationTime(t *testing.T) {
	// Build the same invite twice, some time apart.
	op := &CreateOrgInviteOp{Type: OrgInviteType_ORG_INVITE_TYPE_LINK, Timestamp: timestamppb.New(time.Unix(1700000000, 5))}
	first, err := generateInvite(op)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	second, err := generateInvite(op)
	if err != nil {
		t.Fatal(err)
	}

	// Both replicas can revoke it by the same ID.
	if first.GetId() != second.GetId() {
		t.Fatalf("invite IDs differ: %q and %q", first.GetId(), second.GetId())
	}
}
