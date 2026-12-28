package pack

import "github.com/s4wave/spacewave/core/sobject"

// ExportResult summarizes a completed sneakernet pack export.
type ExportResult struct {
	// Manifest describes the exported pack contents.
	Manifest *sobject.SOSneakernetPackManifest
	// BytesWritten is the total archive size written to the output stream.
	BytesWritten uint64
}
