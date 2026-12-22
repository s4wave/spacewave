package organizations

import (
	"context"

	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/refcount"
)

// Client reads organizations from the cloud.
type Client interface {
	// ListOrganizations returns an encoded api.ListOrgsResponse.
	ListOrganizations(ctx context.Context) ([]byte, error)
	// GetOrganization returns an encoded api.GetOrgResponse.
	GetOrganization(ctx context.Context, orgID string) ([]byte, error)
	// ListOrgInvites returns an encoded api.ListOrgInvitesResponse.
	ListOrgInvites(ctx context.Context, orgID string) ([]byte, error)
}

// Options builds an Organizations.
type Options struct {
	// Client returns the client to read with, or an error while the account has
	// no signer. It is called for each read.
	Client func() (Client, error)
	// Sync brings the account in line with one changed organization.
	Sync func(ctx context.Context, orgID string) error
	// SyncBackoff paces the retries of a failed Sync.
	SyncBackoff *backoff.Backoff
	// SnapshotOptions sets how a failed snapshot read is retried.
	SnapshotOptions *refcount.Options
}
