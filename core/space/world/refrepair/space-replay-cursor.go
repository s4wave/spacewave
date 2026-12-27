//go:build !js

package refrepair

import space_world "github.com/s4wave/spacewave/core/space/world"

// SpaceReplayCursor is the saved replay of one Space.
type SpaceReplayCursor struct {
	// SpaceID is the SharedObject the cursor replays.
	SpaceID string
	// Cursor is the decoded replay.
	Cursor *space_world.ReplayCursor
}
