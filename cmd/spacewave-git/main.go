//go:build !js

// Command spacewave-git is the git of a Spacewave sandbox. It is installed as
// /usr/bin/git and runs Git commands against the checkout of a Git worktree in a
// Space.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	git_cli "github.com/s4wave/spacewave/sdk/git/cli"
)

// main runs one Git command and exits with its code.
func main() {
	os.Exit(run())
}

// run runs the command until it ends or a signal cancels it.
func run() int {
	// Cancel the command on an interrupt.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Run it in the working directory of the process.
	dir, err := os.Getwd()
	if err != nil {
		_, _ = os.Stderr.WriteString("fatal: unable to read the working directory: " + err.Error() + "\n")
		return 128
	}
	return git_cli.Run(ctx, &git_cli.Env{
		Args:    os.Args[1:],
		Dir:     dir,
		Environ: os.Environ(),
		Stdin:   os.Stdin,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
	})
}
