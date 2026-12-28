package pack

import "github.com/s4wave/spacewave/core/sobject"

// ImportResult summarizes a completed sneakernet pack import.
type ImportResult struct {
	// Manifest describes the imported pack contents.
	Manifest *sobject.SOSneakernetPackManifest
	// BlocksImported is the number of verified blocks staged into storage.
	BlocksImported uint64
	// OpsInState is the number of the pack's operations the receiver holds
	// or its checkpoint covers after the import. The import takes at most
	// the pending byte caps of each author, so it can be below the
	// manifest's OpCount; the exporting device keeps the rest for a later
	// pack once a checkpoint covers the taken prefix.
	OpsInState uint64
}
