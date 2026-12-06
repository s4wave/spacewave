// Package os_workspace defines the SkiffOSWorkspace World object contract
// shared by the OS Editor UI and the Spacewave OS build Flowgraph.
package os_workspace

import (
	"errors"
	"strings"
)

// Validate checks that SkiffOSWorkspace has a name, board, and valid layers.
func (w *SkiffOSWorkspace) Validate() error {
	// Require a workspace name and target board.
	if w == nil {
		return errors.New("workspace: config cannot be nil")
	}
	if strings.TrimSpace(w.GetName()) == "" {
		return errors.New("workspace: name is required")
	}
	if strings.TrimSpace(w.GetBoard()) == "" {
		return errors.New("workspace: board is required")
	}

	// Ensure every configured layer carries a non-empty name.
	for _, layer := range w.GetLayers() {
		if strings.TrimSpace(layer.GetName()) == "" {
			return errors.New("workspace: layer name cannot be empty")
		}
	}
	return nil
}
