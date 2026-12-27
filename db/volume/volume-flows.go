package volume

import "time"

// VolumeFlows is the data a volume wrote since it opened.
type VolumeFlows struct {
	// VolumeID is the volume ID.
	VolumeID string
	// Puts are the new blocks of each write path.
	Puts []PutFlow
	// Values are the values of each key family, empty when the storage does
	// not count them.
	Values []ValueFlow
	// BackgroundWaitMax is the longest a commit waited on the storage's
	// background work, such as a background step holding its writer, zero
	// when the storage does not count it.
	BackgroundWaitMax time.Duration
}
