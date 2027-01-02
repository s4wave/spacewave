//go:build !js

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/e2e/runtime"
	"github.com/s4wave/spacewave/e2e/runtime/debugsock"
	"github.com/s4wave/spacewave/e2e/runtime/devwasm"
	"github.com/s4wave/spacewave/e2e/scenario"
)

func buildCheckCommand() *cli.Command {
	// Declare CLI flags for runtime selection, filtering, and failure artifacts.
	var runtimeName string
	var tagsRaw string
	var artifactsDir string
	var timeout time.Duration
	var listOnly bool

	return &cli.Command{
		Name:      "check",
		Usage:     "run e2e/scenario catalog checks against a live browser tab or devwasm",
		ArgsUsage: "[scenario-pattern ...]",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "runtime",
				Usage:       "runtime adapter to drive (debugsock or devwasm)",
				Value:       "debugsock",
				Destination: &runtimeName,
			},
			&cli.StringFlag{
				Name:        "tags",
				Usage:       "comma-separated scenario tags to run",
				Destination: &tagsRaw,
			},
			&cli.StringFlag{
				Name:        "artifacts-dir",
				Usage:       "directory for failure artifacts (defaults to .tmp/spacewave-debug-check/<timestamp>)",
				Destination: &artifactsDir,
			},
			&cli.DurationFlag{
				Name:        "timeout",
				Usage:       "per-step wait timeout for debugsock",
				Value:       30 * time.Second,
				Destination: &timeout,
			},
			&cli.BoolFlag{
				Name:        "list",
				Usage:       "list available check scenarios and exit",
				Destination: &listOnly,
			},
		},
		Action: func(c *cli.Context) error {
			// Build the unified scenario catalog and answer --list without connecting.
			registry := scenario.NewRegistry(scenario.CatalogScenarios()...)
			if listOnly {
				for _, s := range registry.All() {
					fmt.Printf("%s\t%s\n", s.Name, strings.Join(s.Tags, ","))
				}
				return nil
			}

			// Reject a selector that matches nothing before booting a runtime.
			opts := scenario.RunOptions{
				Tags:     scenario.ParseTags(tagsRaw),
				Patterns: c.Args().Slice(),
			}
			if err := registry.CheckSelection(opts); err != nil {
				return err
			}

			// Prepare the requested runtime adapter.
			ctx := c.Context
			var rt runtime.Runtime
			var debugAdapter *debugsock.Adapter
			var cleanup func()
			switch runtimeName {
			case "debugsock":
				client, err := args.BuildClient()
				if err != nil {
					return errors.Wrap(err, "connect to spacewave-debug.sock")
				}
				debugAdapter = debugsock.New(ctx, client, debugsock.Options{Timeout: timeout})
				rt = debugAdapter
				cleanup = func() { _ = debugAdapter.Close() }
			case "devwasm":
				adapter, err := devwasm.New(ctx, devwasm.Options{})
				if err != nil {
					return errors.Wrap(err, "boot devwasm runtime")
				}
				rt = adapter
				cleanup = adapter.Close
			default:
				return errors.Errorf("unsupported runtime %q (expected debugsock or devwasm)", runtimeName)
			}
			defer cleanup()

			// Resolve failure artifact directory and run selected scenarios.
			if artifactsDir == "" {
				artifactsDir = filepath.Join(".tmp", "spacewave-debug-check", time.Now().Format("20060102-150405"))
			}
			var artifactPaths []string
			opts.OnFailure = func(name string, cause error) {
				if debugAdapter == nil {
					return
				}
				if outDir, err := debugAdapter.CaptureFailureArtifacts(artifactsDir, name, cause); err == nil {
					artifactPaths = append(artifactPaths, outDir)
				}
			}
			report := registry.RunFiltered(ctx, rt, opts)
			_, _ = os.Stdout.WriteString(report.String())

			// Surface artifact paths and exit non-zero when any scenario failed.
			var failed []string
			for _, row := range report.Rows {
				if row.Status == scenario.StatusFail {
					failed = append(failed, row.Scenario+": "+row.Reason)
				}
			}
			for _, p := range artifactPaths {
				fmt.Fprintf(os.Stderr, "failure artifacts: %s\n", p)
			}
			if len(failed) > 0 {
				return errors.Errorf("%d scenario(s) failed: %s", len(failed), strings.Join(failed, "; "))
			}
			return nil
		},
	}
}
