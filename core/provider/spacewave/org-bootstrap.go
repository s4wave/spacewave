package provider_spacewave

import (
	"context"
	"net/http"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	s4wave_org "github.com/s4wave/spacewave/sdk/org"
)

// bootstrapOrgSharedObjects creates org SOs for owner-visible orgs in the
// cloud org list that do not yet have a local SharedObject. The account of
// a member who is not an owner creates none: the cloud lets only those who manage
// an organization create its objects.
//
// Detection consults the cloud-side organizations.root_state_so_id back-
// reference (returned via GetOrgResponse.RootStateSoId): the org has a root SO
// when that field is non-empty AND the local SO list contains it. Empty means
// the cloud has not yet seeded the org root SO and we should create it.
func (a *ProviderAccount) bootstrapOrgSharedObjects(ctx context.Context) {
	// Only a session that may change cloud objects creates one.
	if !a.canMutateCloudObjects() {
		return
	}

	// Read the organizations the account owns.
	orgIDs := a.orgs.Owned()
	if len(orgIDs) == 0 {
		return
	}

	// Read current SO list. Index by SO id for membership checks.
	soList := a.soListCtr.GetValue()
	if soList == nil {
		return
	}
	existingSOs := make(map[string]bool)
	for _, entry := range soList.GetSharedObjects() {
		existingSOs[entry.GetRef().GetProviderResourceRef().GetId()] = true
	}

	// Create missing org SOs. The cloud-side
	// organizations.root_state_so_id back-reference is the source of truth
	// for whether the org has a seeded root SO; the local SO list is only
	// used to skip when that root is already mirrored locally.
	for _, orgID := range orgIDs {
		info, err := a.orgs.Fetch(ctx, orgID)
		if err != nil {
			a.le.WithField("org-id", orgID).WithError(err).Debug("bootstrap: failed to fetch org info")
			continue
		}
		rootSO := info.GetRootStateSoId()
		if rootSO != "" && existingSOs[rootSO] {
			continue
		}
		a.createOrgSOForBootstrap(ctx, orgID, info.GetDisplayName())
	}
}

// createOrgSOForBootstrap creates the SharedObject that marks an organization in
// the list of shared objects. It holds no operations: the cloud is the authority
// for the name, members, Spaces and invites of an organization.
func (a *ProviderAccount) createOrgSOForBootstrap(ctx context.Context, orgID, displayName string) {
	// Create the org SO, which another device may have created first.
	le := a.le.WithField("org-id", orgID)
	_, err := a.CreateSharedObject(ctx, orgID, s4wave_org.NewOrgSharedObjectMeta(displayName), sobject.OwnerTypeOrganization, orgID)
	if err != nil {
		var ce *cloudError
		if errors.As(err, &ce) && ce.StatusCode == http.StatusConflict {
			le.WithError(err).Debug("bootstrap: org SO already exists")
			return
		}
		le.WithError(err).Debug("bootstrap: failed to create org SO")
	}
}
