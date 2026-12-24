package volume

import (
	"slices"
)

// CheckIDMatchesAliases checks if the ID matches the value or any alias.
// Returns true if the target id was empty.
func CheckIDMatchesAliases(targetVolID, volID string, aliases []string) bool {
	if targetVolID == "" {
		return true
	}
	if volID == targetVolID {
		return true
	}
	return slices.Contains(aliases, targetVolID)
}
