//go:build !js && !wasip1

// Command spacewave-pack-copy copies what a set of roots reaches from one pack
// store to a clean one, within a connection cap and a byte budget. Package
// packcopy_cli describes the copy.
package main

import (
	"os"

	"github.com/aperturerobotics/cli"
	packcopy_cli "github.com/s4wave/spacewave/cmd/spacewave-pack-copy/cli"
)

// main runs the command the arguments select.
func main() {
	// Describe the commands.
	app := cli.NewApp()
	app.Name = "spacewave-pack-copy"
	app.Usage = "copy what a set of roots reaches into a clean pack store"
	app.Commands = (&packcopy_cli.Args{}).Commands()

	// Run the selected command.
	if err := app.Run(os.Args); err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
}
