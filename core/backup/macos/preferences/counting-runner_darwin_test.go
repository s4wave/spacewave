//go:build darwin

package backup_macos_preferences

import (
	"context"
	"sync/atomic"

	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
)

// countingCommandRunner wraps a CommandRunner and counts defaults export invocations.
type countingCommandRunner struct {
	// inner executes the real host commands.
	inner backup_macos.CommandRunner
	// defaultsExports counts how many defaults export calls were issued.
	defaultsExports atomic.Int64
}

// Run forwards req to inner while counting defaults export invocations.
func (c *countingCommandRunner) Run(ctx context.Context, req backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
	if req.Name == "defaults" {
		for _, arg := range req.Args {
			if arg == "export" {
				c.defaultsExports.Add(1)
				break
			}
		}
	}
	return c.inner.Run(ctx, req)
}

// LookPath forwards file resolution to inner.
func (c *countingCommandRunner) LookPath(file string) (string, error) {
	return c.inner.LookPath(file)
}

// _ is a type assertion
var _ backup_macos.CommandRunner = ((*countingCommandRunner)(nil))
