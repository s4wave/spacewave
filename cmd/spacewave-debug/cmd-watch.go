//go:build !js

package main

import (
	"os"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
)

func buildWatchCommand() *cli.Command {
	var filePath string
	var interval time.Duration
	return &cli.Command{
		Name:  "watch",
		Usage: "repeatedly evaluate a JS file at an interval",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "file",
				Aliases:     []string{"f"},
				Usage:       "path to JavaScript file to evaluate",
				Destination: &filePath,
				Required:    true,
			},
			&cli.DurationFlag{
				Name:        "interval",
				Aliases:     []string{"i"},
				Usage:       "polling interval",
				Value:       2 * time.Second,
				Destination: &interval,
			},
		},
		Action: func(c *cli.Context) error {
			// Require an interval the ticker accepts.
			if interval <= 0 {
				return errors.Errorf("interval %s must be positive", interval)
			}

			// Keep the repeated JavaScript evaluations within the command lifetime.
			ctx := c.Context
			ticker := time.NewTicker(interval) //gostyle:timer deadline
			defer ticker.Stop()

			// Read the JavaScript file for each evaluation against the running page.
			run := func() error {
				data, err := os.ReadFile(filePath)
				if err != nil {
					return errors.Wrapf(err, "read %s", filePath)
				}
				return args.EvalCode(ctx, string(data))
			}

			// Run immediately on first tick.
			if err := run(); err != nil {
				os.Stderr.WriteString(err.Error() + "\n")
			}

			// Evaluate the JavaScript file on each tick until command cancellation.
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					if err := run(); err != nil {
						os.Stderr.WriteString(err.Error() + "\n")
					}
				}
			}
		},
	}
}
