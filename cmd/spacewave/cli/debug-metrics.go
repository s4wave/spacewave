//go:build !js

package spacewave_cli

import (
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
)

// newDebugMetricsCommand builds the command that prints the running daemon's
// Prometheus metric families, one JSON object to a line. Counters run from
// process start, so a rate is the difference of two readings over the time
// between them.
func newDebugMetricsCommand() *cli.Command {
	var statePath string
	return &cli.Command{
		Name:      "metrics",
		Usage:     "print the running daemon's Prometheus metrics as JSON, one family per line",
		ArgsUsage: "[name-prefix...]",
		Flags:     []cli.Flag{statePathFlag(&statePath), socketPathFlag()},
		Action: func(c *cli.Context) error {
			// Gather every family from the daemon.
			client, err := connectDaemonFromContext(c.Context, c, statePath)
			if err != nil {
				return errors.Wrap(err, "connect daemon")
			}
			defer client.close()
			families, err := client.root.GatherMetrics(c.Context)
			if err != nil {
				return errors.Wrap(err, "gather metrics")
			}

			// Print those a prefix selects, or all without one.
			prefixes := c.Args().Slice()
			for _, family := range families {
				if len(prefixes) != 0 && !hasAnyPrefix(family.GetName(), prefixes) {
					continue
				}
				data, err := family.MarshalJSON()
				if err != nil {
					return err
				}
				if _, err := c.App.Writer.Write(append(data, '\n')); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// hasAnyPrefix reports whether name starts with one of prefixes.
func hasAnyPrefix(name string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
