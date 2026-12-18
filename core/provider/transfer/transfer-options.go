package provider_transfer

import "context"

// TransferOptions carries the optional collaborators of a Transfer. The zero
// value is valid: no cleanup, no checkpointing, and no space-ID filter.
type TransferOptions struct {
	// Cleanup deletes each Space from the source once the target holds it,
	// in Merge and Migrate.
	Cleanup CleanupSource
	// DeleteSource deletes the source account, its sessions first and then its
	// volume, after Cleanup has deleted every moved Space. An error means the
	// account is still listed and whole, so a retry resumes, or that its
	// volume delete failed after its sessions went, leaving the volume
	// unlisted on disk. Either way the run fails.
	DeleteSource func(ctx context.Context) error
	// Checkpoint persists resumable transfer progress.
	Checkpoint CheckpointStore
	// FilterSpaceIDs restricts the transfer to the listed Space IDs. With
	// Cleanup set, Merge and Migrate delete the whole source account, so they
	// refuse a filter that leaves out a Space.
	FilterSpaceIDs []string
	// CopyIdentity copies the source's peer key to the target. Migrate signs
	// the target Spaces with that key, so Execute runs it after every Space
	// reaches the target and before Cleanup deletes the source.
	CopyIdentity func(ctx context.Context) error
}
