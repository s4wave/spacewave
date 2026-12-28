package pack

import "github.com/s4wave/spacewave/core/sobject"

// InspectResult holds the manifest and sorted hex block keys of a sneakernet pack.
type InspectResult struct {
	// Manifest describes the inspected pack contents.
	Manifest *sobject.SOSneakernetPackManifest
	// BlockKeys lists the hex block keys carried by the pack in sorted order.
	BlockKeys []string
}
