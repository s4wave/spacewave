package s4wave_flowgraph

import (
	"context"
	"strconv"

	"github.com/aperturerobotics/controllerbus/bus"
)

// ReadDrafts says, by node ID, why each node of the graph whose type nothing
// supplies cannot run here. A node whose type is supplied has no entry. b
// answers for plugin node types and engineID selects the World's plugins. The
// lookup starts no plugin. A nil b knows no plugin, so a plugin type is left
// out rather than reported missing.
func ReadDrafts(ctx context.Context, b bus.Bus, engineID string, graph *Flowgraph) (map[string]string, error) {
	var drafts map[string]string
	reasons := make(map[string]string)
	for id, node := range graph.GetNodes() {
		// Look up each distinct type once.
		typeID := node.GetTypeId()
		reason, known := reasons[typeID]
		if !known {
			var err error
			reason, err = readDraftReason(ctx, b, engineID, typeID)
			if err != nil {
				return nil, err
			}
			reasons[typeID] = reason
		}

		// Record only the nodes that cannot run.
		if reason == "" {
			continue
		}
		if drafts == nil {
			drafts = make(map[string]string)
		}
		drafts[id] = reason
	}
	return drafts, nil
}

// readDraftReason says why nothing supplies typeID, or returns an empty string
// when something does.
func readDraftReason(ctx context.Context, b bus.Bus, engineID, typeID string) (string, error) {
	// Decide a type no plugin may register without a lookup.
	if err := validateNodeTypeID(typeID); err != nil {
		return err.Error(), nil
	}
	if b == nil || !isPluginNodeTypeID(typeID) {
		return "", nil
	}

	// Ask the loaded plugins for the rest.
	supplied, err := ExCheckFlowgraphNodeType(ctx, b, engineID, typeID)
	if err != nil || supplied {
		return "", err
	}
	return "no plugin loaded here supplies node type " + strconv.Quote(typeID), nil
}
