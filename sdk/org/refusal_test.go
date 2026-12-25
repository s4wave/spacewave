package s4wave_org

import (
	"context"
	"testing"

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
