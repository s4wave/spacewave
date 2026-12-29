package core_backup

import space_world "github.com/s4wave/spacewave/core/space/world"

// PeerBackfillTarget identifies one off-Mac peer computer running World
// backfill for a Space. Callers may supply Engine to read live backfill state
// or State for an already-observed snapshot.
type PeerBackfillTarget struct {
	// SpaceID is the Space covered by this peer computer.
	SpaceID string
	// PeerID is the remote peer identifier of the second personal computer.
	PeerID string
	// Engine is the peer's live BackfillEngine when available in-process.
	Engine space_world.BackfillEngine
	// State is a previously observed BackfillState used when Engine is nil.
	State *space_world.BackfillState
}
