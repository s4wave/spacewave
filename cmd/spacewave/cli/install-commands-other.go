//go:build !js && !windows && !linux

package spacewave_cli

import "github.com/aperturerobotics/cli"

// appendInstallCommands adds nothing because only the Windows and Linux apps
// install themselves.
func appendInstallCommands(commands []*cli.Command) []*cli.Command {
	return commands
}
