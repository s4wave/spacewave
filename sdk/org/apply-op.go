package s4wave_org

import (
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

// applyUpdateOrg applies an UpdateOrgOp to the state.
func applyUpdateOrg(state *OrgState, op *UpdateOrgOp) error {
	switch body := op.GetBody().(type) {
	case *UpdateOrgOp_UpdateDisplayName:
		state.DisplayName = body.UpdateDisplayName.GetDisplayName()
	case *UpdateOrgOp_AddMember:
		member := body.AddMember.GetMember()
		if member == nil {
			return world.NewOpRefusedError(errors.New("member is required"))
		}
		for _, m := range state.Members {
			if m.GetAccountId() == member.GetAccountId() {
				return world.NewOpRefusedError(errors.New("member already exists"))
			}
		}
		state.Members = append(state.Members, member.CloneVT())
	case *UpdateOrgOp_RemoveMember:
		accountID := body.RemoveMember.GetAccountId()
		idx := slices.IndexFunc(state.Members, func(m *OrgMemberInfo) bool { return m.GetAccountId() == accountID })
		if idx < 0 {
			return world.NewOpRefusedError(errors.New("member not found"))
		}
		state.Members = append(state.Members[:idx], state.Members[idx+1:]...)
	case *UpdateOrgOp_AddChildSo:
		soID := body.AddChildSo.GetSharedObjectId()
		for _, c := range state.ChildSharedObjects {
			if c.GetSharedObjectId() == soID {
				return world.NewOpRefusedError(errors.New("child SO already exists"))
			}
		}
		state.ChildSharedObjects = append(state.ChildSharedObjects, &OrgChildRef{SharedObjectId: soID})
	case *UpdateOrgOp_RemoveChildSo:
		soID := body.RemoveChildSo.GetSharedObjectId()
		idx := slices.IndexFunc(state.ChildSharedObjects, func(c *OrgChildRef) bool { return c.GetSharedObjectId() == soID })
		if idx < 0 {
			return world.NewOpRefusedError(errors.New("child SO not found"))
		}
		state.ChildSharedObjects = append(state.ChildSharedObjects[:idx], state.ChildSharedObjects[idx+1:]...)
	case *UpdateOrgOp_CreateInvite:
		invite, err := generateInvite(body.CreateInvite)
		if err != nil {
			return err
		}
		state.Invites = append(state.Invites, invite)
	case *UpdateOrgOp_RevokeInvite:
		invID := body.RevokeInvite.GetInviteId()
		idx := slices.IndexFunc(state.Invites, func(inv *OrgInvite) bool { return inv.GetId() == invID })
		if idx < 0 {
			return world.NewOpRefusedError(errors.New("invite not found"))
		}
		state.Invites = append(state.Invites[:idx], state.Invites[idx+1:]...)
	case *UpdateOrgOp_JoinViaInvite:
		if err := applyJoinViaInvite(state, body.JoinViaInvite); err != nil {
			return err
		}
	default:
		return world.NewOpRefusedError(errors.New("unknown update body"))
	}
	return nil
}
