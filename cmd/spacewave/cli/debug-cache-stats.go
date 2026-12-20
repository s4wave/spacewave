//go:build !js

package spacewave_cli

import (
	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	s4wave_trace "github.com/s4wave/spacewave/sdk/trace"
)

// newDebugCacheStatsCommand builds the command that prints the running
// daemon's read cache counters as JSON. The counters run from process start,
// so a rate is the difference of two readings over the time between them.
func newDebugCacheStatsCommand() *cli.Command {
	var statePath string
	return &cli.Command{
		Name:  "cache-stats",
		Usage: "print the running daemon's block and decoded-block cache counters as JSON",
		Flags: []cli.Flag{statePathFlag(&statePath), socketPathFlag()},
		Action: func(c *cli.Context) error {
			// Connect to the protected socket the other debug commands use.
			client, err := connectDebugTraceDaemon(c.Context, c, statePath, effectiveSocketPath(c, ""))
			if err != nil {
				return errors.Wrap(err, "connect daemon")
			}
			defer client.close()

			// Read one snapshot and print it for scripts.
			traceClient := s4wave_trace.NewSRPCTraceServiceClient(client.srpc)
			resp, err := traceClient.GetCacheStats(c.Context, &s4wave_trace.GetCacheStatsRequest{})
			if err != nil {
				return errors.Wrap(err, "get cache stats")
			}
			data, err := resp.MarshalJSON()
			if err != nil {
				return err
			}
			_, err = c.App.Writer.Write(append(data, '\n'))
			return err
		},
	}
}
