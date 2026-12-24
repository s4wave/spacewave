package space_world

import (
	"slices"
	"strings"
)

// ForkedWritesEnv selects the Spaces whose remote writes run on a private fork
// when their client reruns them, taking the World's writer only to commit. It
// is read when a Space opens, as switchedOn describes.
const ForkedWritesEnv = "SPACEWAVE_WORLD_FORKED_WRITES"

// GroupedWritesEnv selects the Spaces that write the operations waiting for
// the SharedObject with one state write, when their SharedObject can. It is
// read when a Space opens, as switchedOn describes.
const GroupedWritesEnv = "SPACEWAVE_WORLD_GROUPED_WRITES"

// switchedOn reports whether a per-Space switch with this value covers the
// Space spaceID: "on" covers every Space, and any other value is a
// comma-separated list of the Space IDs it covers.
func switchedOn(value, spaceID string) bool {
	return value == "on" || slices.ContainsFunc(strings.Split(value, ","), func(id string) bool {
		return spaceID != "" && strings.TrimSpace(id) == spaceID
	})
}
