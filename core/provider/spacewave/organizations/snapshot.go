package organizations

import (
	"context"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
)

// Snapshot is the details of one organization.
type Snapshot struct {
	// Info is the organization with its members and Spaces.
	Info *api.GetOrgResponse
	// Invites is the open invites, which only an owner may read. It is empty for
	// other roles.
	Invites *api.ListOrgInvitesResponse
	// RoleID is this account's role.
	RoleID string
}

// Snapshot returns the cached details of one organization, fetching them on a
// miss. The caller may change what it gets.
func (o *Organizations) Snapshot(ctx context.Context, orgID string) (*Snapshot, error) {
	// Fail at once without a signer, where a fetch would wait for one.
	if orgID == "" {
		return nil, errors.New("organization id is required")
	}
	if _, err := o.client(); err != nil {
		return nil, err
	}

	// Hand out a copy of the shared snapshot.
	snap, err := o.snapshots.Get(ctx, orgID)
	if err != nil {
		return nil, err
	}
	return &Snapshot{Info: snap.Info.CloneVT(), Invites: snap.Invites.CloneVT(), RoleID: snap.RoleID}, nil
}

// Invalidate drops the details of one organization.
func (o *Organizations) Invalidate(orgID string) {
	o.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		o.snapshots.Invalidate(orgID)
		broadcast()
	})
}

// Fetch reads one organization from the cloud, past the cache.
func (o *Organizations) Fetch(ctx context.Context, orgID string) (*api.GetOrgResponse, error) {
	// Read the organization with the current client.
	cli, err := o.client()
	if err != nil {
		return nil, err
	}
	data, err := cli.GetOrganization(ctx, orgID)
	if err != nil {
		return nil, errors.Wrapf(err, "get organization %s", orgID)
	}

	// Decode it.
	info := &api.GetOrgResponse{}
	if err := info.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal organization info")
	}
	return info, nil
}

// fetchSnapshot reads the details of one organization from the cloud.
func (o *Organizations) fetchSnapshot(ctx context.Context, orgID string) (*Snapshot, error) {
	// Read the organization and this account's role in it.
	info, err := o.Fetch(ctx, orgID)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{Info: info, Invites: &api.ListOrgInvitesResponse{}}
	list, err := o.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, org := range list {
		if org.GetId() == orgID {
			snap.RoleID = org.GetRole()
		}
	}

	// Read the invites, which the cloud shows only to an owner.
	if !IsOwnerRole(snap.RoleID) {
		return snap, nil
	}
	cli, err := o.client()
	if err != nil {
		return nil, err
	}
	data, err := cli.ListOrgInvites(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if err := snap.Invites.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal invite list")
	}
	return snap, nil
}
