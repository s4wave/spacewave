package s4wave_flowgraph

import (
	"maps"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// coreNodeTypes is the set of node type IDs every build supplies without a
// plugin. An edit is checked against it because the process that serves the
// graph, such as a browser, may not run the controller that compiles them.
var coreNodeTypes = map[string]struct{}{
	StepNodeTypeID:         {},
	TCPPortNodeTypeID:      {},
	LocalPortNodeTypeID:    {},
	CheckoutRootNodeTypeID: {},
	CameraNodeTypeID:       {},
	TrackRelayNodeTypeID:   {},
	DisplayNodeTypeID:      {},
	RemoteShellNodeTypeID:  {},
	SshClientNodeTypeID:    {},
	ForgeWorkerNodeTypeID:  {},
	OSHostNodeTypeID:       {},
	EventSourceNodeTypeID:  {},
	ObjectSinkNodeTypeID:   {},
	PaperNodeTypeID:        {},
	"alarm/watch":          {},
	"apriltag-detector":    {},
	"display-wall":         {},
	"drone-follower":       {},
	"drone-sim":            {},
	"os/system":            {},
	"pose-recorder":        {},
	"sobject/replica":      {},
	"spacewave/sandbox":    {},
	"spatial-lighting":     {},
	"timeline-runner":      {},
	"unixfs/linked-folder": {},
}

// CoreNodeTypeIDs returns the node type IDs every build supplies, sorted.
func CoreNodeTypeIDs() []string {
	return slices.Sorted(maps.Keys(coreNodeTypes))
}

// isPluginNodeTypeID reports whether a plugin may register typeID. A plugin's
// node type ID is a slash-separated path, and a core one may be bare.
func isPluginNodeTypeID(typeID string) bool {
	_, core := coreNodeTypes[typeID]
	return !core && strings.Contains(typeID, "/")
}

// validateNodeTypeID refuses a type ID that nothing can ever supply: one that
// is neither a core node type nor a path a plugin may register.
func validateNodeTypeID(typeID string) error {
	if _, core := coreNodeTypes[typeID]; core || isPluginNodeTypeID(typeID) {
		return nil
	}
	return errors.Errorf("unknown node type %q: it is not built in, and a plugin's node type has a slash, such as flowgraph/stream-echo", typeID)
}
