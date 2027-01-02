//go:build !js

package cli

import (
	"os"
	"time"

	"github.com/aperturerobotics/cli"

	s4wave_debug "github.com/s4wave/spacewave/sdk/debug"
)

// RunWait polls until the debug bridge is ready and responds.
func (a *ClientArgs) RunWait(c *cli.Context) error {
	// Tell the user what the command waits for.
	ctx := c.Context
	w := os.Stderr
	w.WriteString("waiting for debug bridge...")

	// Probe the bridge until it responds.
	for {
		svc, err := a.BuildClient()
		if err == nil {
			_, err = svc.GetPageInfo(ctx, &s4wave_debug.GetPageInfoRequest{})
		}
		if err == nil {
			w.WriteString(" ready\n")
			return nil
		}

		// Close the failed connection, so the next probe dials the socket again.
		a.resetClient()
		select {
		case <-ctx.Done():
			return ctx.Err()
		//gostyle:timer external the daemon socket belongs to another process
		case <-time.After(500 * time.Millisecond):
		}
	}
}
