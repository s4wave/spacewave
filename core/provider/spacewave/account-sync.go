package provider_spacewave

import (
	"context"

	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
)

// pendingParticipantSyncKey identifies a pending participant reconciliation task.
type pendingParticipantSyncKey struct {
	// soID is the shared object id.
	soID string
	// accountID is the target account to enroll.
	accountID string
}

// memberSessionSyncKey identifies a member session reconciliation task.
type memberSessionSyncKey struct {
	// soID is the shared object id.
	soID string
	// sessionPeerID is the member session peer id.
	sessionPeerID string
	// accountID is the target account id for add events.
	accountID string
	// added is true for session_added and false for session_removed.
	added bool
}

// syncOrganization brings the account in line with one changed organization: it
// reloads the lists, enrolls members in the Spaces the account owns there and
// creates any missing organization SharedObject.
func (a *ProviderAccount) syncOrganization(ctx context.Context, orgID string) error {
	// Only a session that may change cloud objects syncs organizations.
	if !a.canMutateCloudObjects() {
		return nil
	}

	// Reload the lists. A failed organization refresh leaves the last list.
	a.refreshOrganizationsOrWarn(ctx)
	if err := a.RefreshSharedObjectList(ctx); err != nil {
		return errors.Wrap(err, "refresh shared object list")
	}

	// Enroll members and create the missing SharedObjects.
	if err := a.reconcileOwnedOrganizationSpaces(ctx, orgID); err != nil {
		return errors.Wrap(err, "reconcile owned organization spaces")
	}
	a.bootstrapOrgSharedObjects(ctx)
	return nil
}

// refreshOrganizationsOrWarn refreshes the organization list for work that can
// go on with the last one.
func (a *ProviderAccount) refreshOrganizationsOrWarn(ctx context.Context) {
	if err := a.orgs.Refresh(ctx); err != nil {
		a.le.WithError(err).Warn("failed to fetch org list")
	}
}

// buildPendingParticipantSyncRoutine constructs the keyed pending participant routine.
func (a *ProviderAccount) buildPendingParticipantSyncRoutine(
	key pendingParticipantSyncKey,
) (keyed.Routine, struct{}) {
	return func(ctx context.Context) error {
		if !a.canMutateCloudObjects() {
			return nil
		}
		return a.reconcilePendingParticipant(ctx, key.soID, key.accountID)
	}, struct{}{}
}

// buildMemberSessionSyncRoutine constructs the keyed member session routine.
func (a *ProviderAccount) buildMemberSessionSyncRoutine(
	key memberSessionSyncKey,
) (keyed.Routine, struct{}) {
	return func(ctx context.Context) error {
		// Only a session that may change cloud objects syncs members.
		if !a.canMutateCloudObjects() {
			return nil
		}

		// Enroll an added session or revoke a removed one.
		var err error
		if key.added {
			err = a.reconcileMemberSession(ctx, key.soID, key.accountID, key.sessionPeerID)
		} else {
			err = a.revokeMemberSession(ctx, key.soID, key.sessionPeerID)
		}

		// Drop the task when the shared object can never mount.
		if isTerminalSharedObjectMountError(err) {
			a.le.WithError(err).
				WithField("sobject-id", key.soID).
				WithField("session-peer-id", key.sessionPeerID).
				Warn("member session sync hit terminal shared object mount error")
			return nil
		}
		return err
	}, struct{}{}
}
