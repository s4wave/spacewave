//go:build !js

package main

import (
	"strings"
	"testing"

	"github.com/aperturerobotics/cli"
)

// TestWatchRejectsInterval checks that an interval no ticker accepts is an
// error, not a panic.
func TestWatchRejectsInterval(t *testing.T) {
	for _, interval := range []string{"0s", "-1s"} {
		app := cli.NewApp()
		app.Commands = []*cli.Command{buildWatchCommand()}
		err := app.Run([]string{"test", "watch", "--file", "x.js", "--interval", interval})
		if err == nil || !strings.Contains(err.Error(), "must be positive") {
			t.Errorf("interval %s: %v, want an error", interval, err)
		}
	}
}
