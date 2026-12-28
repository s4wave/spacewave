//go:build !js

package goscriptbench

import (
	"github.com/pkg/errors"
)

// StateBoundary declares state retained and recreated between samples.
type StateBoundary struct {
	// Retained declares state preserved between samples.
	Retained []string
	// Recreated declares state replaced between samples.
	Recreated []string
}

// Validate checks that every state declaration is present and unambiguous.
func (s StateBoundary) Validate() error {
	// Require non-empty retained and recreated state declarations.
	if len(s.Retained) == 0 || len(s.Recreated) == 0 {
		return errors.New("retained and recreated state declarations are required")
	}
	retained := make(map[string]struct{}, len(s.Retained))
	for _, name := range s.Retained {
		if name == "" {
			return errors.New("retained state contains an empty declaration")
		}
		if _, dup := retained[name]; dup {
			return errors.Errorf("retained state declaration %q is duplicated", name)
		}
		retained[name] = struct{}{}
	}
	recreated := make(map[string]struct{}, len(s.Recreated))
	for _, name := range s.Recreated {
		if name == "" {
			return errors.New("recreated state contains an empty declaration")
		}
		if _, dup := recreated[name]; dup {
			return errors.Errorf("recreated state declaration %q is duplicated", name)
		}
		if _, overlap := retained[name]; overlap {
			return errors.Errorf("state declaration %q is both retained and recreated", name)
		}
		recreated[name] = struct{}{}
	}
	return nil
}
