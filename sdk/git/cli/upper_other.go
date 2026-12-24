//go:build !linux

package git_cli

// findUpper returns nil, because only Linux has overlay mounts.
func (c *command) findUpper() (upperLayer, error) {
	return nil, nil
}
