package provider_transfer

import (
	"context"

	"github.com/s4wave/spacewave/core/provider"
)

// TransferOptions carries the optional collaborators of a Transfer. The zero
// value is valid: no cleanup, no checkpointing, and no space-ID filter.
type TransferOptions struct {
	// Cleanup deletes each Space from the source once the target holds it,
	// in Merge and Migrate.
	Cleanup CleanupSource
	// DeleteSource deletes the source account after Cleanup has deleted every
	// moved Space: it turns the account's sessions DELETING, deletes its
	// volume and then removes the sessions. An error means the account is
	// still listed ACTIVE and whole, so a retry resumes, or that its sessions
	// are DELETING, so the next startup or mount finishes the delete. Either
	// way the run fails.
	DeleteSource func(ctx context.Context) error
	// Checkpoint persists resumable transfer progress. It lives on the source
	// account's volume, so a DeleteSource that succeeds removes it too.
	Checkpoint CheckpointStore
	// SourceSession names the source session the run moves from. The checkpoint
	// records it so a resume verifies its session index still names it.
	SourceSession *provider.ProviderResourceRef
	// TargetSession names the target session the run moves to. The checkpoint
	// records it so a resume verifies its session index still names it.
	TargetSession *provider.ProviderResourceRef
	// FilterSpaceIDs restricts the transfer to the listed Space IDs. With
	// Cleanup set, Merge and Migrate delete the whole source account, so they
	// refuse a filter that leaves out a Space.
	FilterSpaceIDs []string
	// CopyIdentity copies the source's peer key to the target. Migrate signs
	// the target Spaces with that key, so Execute runs it after every Space
	// reaches the target and before Cleanup deletes the source.
	CopyIdentity func(ctx context.Context) error
}
