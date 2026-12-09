package storage

// MovePhase identifies a step of a Space storage move.
type MovePhase int

const (
	// MovePhaseFetch copies blocks held only by the previous backend locally.
	MovePhaseFetch MovePhase = iota + 1
	// MovePhaseUpload waits for the destination backend to hold every block.
	MovePhaseUpload
	// MovePhaseDone reports the completed storage move.
	MovePhaseDone
)

// MoveProgress reports progress while moving a Space between storage backends.
type MoveProgress struct {
	// Phase is the current move step.
	Phase MovePhase
	// Fetched is the number of blocks checked during the fetch phase.
	Fetched int
	// Total is the total number of blocks checked during the fetch phase.
	Total int
	// Upload is the destination backend's upload status during upload.
	Upload UploadStatus
}
