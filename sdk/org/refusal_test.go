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

// orgSORefusalCases are SharedObject operations the org state refuses.
func orgSORefusalCases() map[string]*OrgSOOp {
	update := func(body isUpdateOrgOp_Body) *OrgSOOp {
		return &OrgSOOp{Body: &OrgSOOp_UpdateOrg{UpdateOrg: &UpdateOrgOp{Body: body}}}
	}
	return map[string]*OrgSOOp{
		"member required": update(&UpdateOrgOp_AddMember{AddMember: &AddOrgMember{}}),
		"member not found": update(&UpdateOrgOp_RemoveMember{
			RemoveMember: &RemoveOrgMember{AccountId: "missing"},
		}),
		"invite not found": update(&UpdateOrgOp_RevokeInvite{
			RevokeInvite: &RevokeOrgInviteOp{InviteId: "missing"},
		}),
		"invite type required": update(&UpdateOrgOp_CreateInvite{CreateInvite: &CreateOrgInviteOp{}}),
		"unknown update body":  update(nil),
		"unknown org op":       {},
	}
}

// TestApplyOrgSOOpRefusalIsNotWorldType pins that the SharedObject apply of
// OrgState refuses with the org's own type, not a *world.OpRefusedError.
func TestApplyOrgSOOpRefusalIsNotWorldType(t *testing.T) {
	// Apply each refused operation to an initialized organization.
	state, err := (&OrgState{DisplayName: "org"}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	for name, op := range orgSORefusalCases() {
		opData, err := op.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		_, err = ApplyOrgSOOp(t.Context(), state, opData, "")

		// The refusal is an org refusal and never a World type.
		if !IsOrgOpRefusedError(err) {
			t.Fatalf("%s: err = %v, want *OrgOpRefusedError", name, err)
		}
		if world.IsOpRefusedError(err) {
			t.Fatalf("%s: SharedObject apply returned a World refusal type", name)
		}
	}

	// Refuse deleting an organization that still has child shared objects.
	state, err = (&OrgState{ChildSharedObjects: []*OrgChildRef{{SharedObjectId: "child"}}}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	opData, err := MarshalDeleteOrgSOOp(&DeleteOrganizationOp{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ApplyOrgSOOp(t.Context(), state, opData, "")
	if !IsOrgOpRefusedError(err) || world.IsOpRefusedError(err) {
		t.Fatalf("delete with children: err = %v, want *OrgOpRefusedError only", err)
	}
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

	// A refusal of the state is a typed refusal that does not wait.
	op := &UpdateOrgOp{
		OrgObjectKey: objKey,
		Body: &UpdateOrgOp_RemoveMember{
			RemoveMember: &RemoveOrgMember{AccountId: "missing"},
		},
	}
	sysErr, err := op.ApplyWorldOp(ctx, nil, ws, "")
	if sysErr || !world.IsOpRefusedError(err) {
		t.Fatalf("remove missing member: sysErr=%v err=%v, want typed refusal", sysErr, err)
	}
	if !IsOrgOpRefusedError(err) {
		t.Fatalf("typed refusal lost its org cause: %v", err)
	}

	// A missing org object is a typed refusal.
	missing := &UpdateOrgOp{OrgObjectKey: "org/missing", Body: op.Body}
	sysErr, err = missing.ApplyWorldOp(ctx, nil, ws, "")
	if sysErr || !world.IsOpRefusedError(err) {
		t.Fatalf("missing org: sysErr=%v err=%v, want typed refusal", sysErr, err)
	}

	// A failed object lookup is a system error that waits, not a refusal.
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
