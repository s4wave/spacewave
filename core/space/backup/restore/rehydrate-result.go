package space_backup_restore

import (
	"github.com/s4wave/spacewave/core/sobject"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
)

// RehydrateResult summarizes the fresh writable Space created or populated by
// RehydrateSpace.
type RehydrateResult struct {
	// SpaceRef is the SharedObjectRef of the newly created Space, nil when
	// TargetEngine was supplied by the caller.
	SpaceRef *sobject.SharedObjectRef
	// SpaceID is the ID of the rehydrated Space.
	SpaceID string
	// ObjectsCopied is the number of non-Secret World objects imported.
	ObjectsCopied int
	// BlocksCopied is the number of unique blocks written into the target Space.
	BlocksCopied int
	// QuadsCopied is the number of World graph quads imported.
	QuadsCopied int
	// SecretsRestored lists the object keys of re-created Secrets.
	SecretsRestored []string
	// SkippedSecrets lists secrets that were unauthorized at backup time and
	// therefore not re-created.
	SkippedSecrets []*space_backup.SkippedSecret
	// UnresolvedRefs lists the refs found in the bytes of blocks copied verbatim
	// that neither the blocks' recorded lists nor the backup hold. Each is a lost
	// block, or file content that looks like a ref.
	UnresolvedRefs []string
}
