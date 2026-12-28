// Package flowgraph_registry carries plugin node declarations and compiler RPCs.
package flowgraph_registry

import (
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// Validate requires a namespaced type ID, a display name and distinct config
// declarations, with the plugin config IDs a subset of the config IDs.
//
// A plugin type ID is a slash-separated path of nonempty segments, such as
// "flowgraph/stream-echo". Core node type IDs are bare, so the slash keeps a
// plugin from claiming a core ID and having the Device compile a core node
// with the plugin's compiler.
func (n *NodeType) Validate() error {
	// Require metadata that the Device uses to resolve and label the node.
	if n.GetTypeId() == "" || n.GetDisplayName() == "" {
		return errors.New("node type ID and display name are required")
	}

	// Keep plugin IDs disjoint from the bare core IDs.
	segments := strings.Split(n.GetTypeId(), "/")
	if len(segments) < 2 || slices.Contains(segments, "") {
		return errors.Errorf("node type ID %q must be a slash-separated namespaced path", n.GetTypeId())
	}

	// Keep the allowed controller set unambiguous.
	ids := make(map[string]struct{}, len(n.GetConfigIds()))
	for _, id := range n.GetConfigIds() {
		if _, exists := ids[id]; id == "" || exists {
			return errors.New("node type config IDs must be nonempty and distinct")
		}
		ids[id] = struct{}{}
	}

	// Run in the plugin only configs the compiler declares, each once.
	plugin := make(map[string]struct{}, len(n.GetPluginConfigIds()))
	for _, id := range n.GetPluginConfigIds() {
		if _, declared := ids[id]; !declared {
			return errors.Errorf("plugin config ID %q is not a declared config ID", id)
		}
		if _, exists := plugin[id]; exists {
			return errors.Errorf("plugin config ID %q is listed twice", id)
		}
		plugin[id] = struct{}{}
	}

	// Keep the service grant unambiguous.
	return validateDistinctNonEmpty(n.GetPluginServiceIds(), "plugin service IDs must be nonempty and distinct")
}

// validateDistinctNonEmpty requires every entry in values to be nonempty and unique.
func validateDistinctNonEmpty(values []string, message string) error {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if _, exists := seen[value]; value == "" || exists {
			return errors.New(message)
		}
		seen[value] = struct{}{}
	}
	return nil
}
