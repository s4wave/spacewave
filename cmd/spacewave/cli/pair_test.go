//go:build !js

package spacewave_cli

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	os_skiff_wifiaware "github.com/s4wave/spacewave/os/skiff/wifiaware"
	"github.com/sirupsen/logrus"
)

// TestPairNearbyCommandRegistered verifies "spacewave pair nearby" is present
// in the top-level CLI command tree and enforces the 10-minute beacon cap.
func TestPairNearbyCommandRegistered(t *testing.T) {
	// Locate the top-level "pair" command and its "nearby" subcommand.
	cmds := NewCliCommands(nil, nil, nil, nil, nil, nil)
	var pairCmd *cli.Command
	for _, cmd := range cmds {
		if cmd.Name == "pair" {
			pairCmd = cmd
			break
		}
	}
	if pairCmd == nil {
		t.Fatal("top-level pair command missing from NewCliCommands")
	}
	var nearbyCmd *cli.Command
	for _, sub := range pairCmd.Subcommands {
		if sub.Name == "nearby" {
			nearbyCmd = sub
			break
		}
	}
	if nearbyCmd == nil {
		t.Fatal("nearby subcommand missing from pair command")
	}

	// Verify timeouts exceeding 10 minutes are rejected.
	app := &cli.App{Commands: []*cli.Command{pairCmd}}
	if err := app.Run([]string{"spacewave", "pair", "nearby", "--yes", "--timeout", "15m"}); err == nil {
		t.Fatal("expected error for --timeout 15m (> 10m cap)")
	}
}

// TestPairNearbyRunWithSimDrivers exercises the CLI nearby pairing action over
// two simulated Wi-Fi Aware drivers.
func TestPairNearbyRunWithSimDrivers(t *testing.T) {
	// Create two simulated NAN drivers and run offer + join CLI args concurrently.
	radio := wifiaware.NewSimRadio()
	drvOffer := radio.NewDriver("cli-offer")
	drvJoin := radio.NewDriver("cli-join")
	t.Cleanup(func() {
		_ = drvOffer.Close()
		_ = drvJoin.Close()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	offerArgs := &pairNearbyArgs{yes: true, timeout: 5 * time.Second}
	joinArgs := &pairNearbyArgs{join: true, yes: true, timeout: 5 * time.Second}
	errCh := make(chan error, 2)
	go func() { errCh <- offerArgs.runWithDriver(ctx, le, drvOffer, "json") }()
	go func() { errCh <- joinArgs.runWithDriver(ctx, le, drvJoin, "json") }()
	for range 2 {
		if err := <-errCh; err != nil {
			t.Fatalf("pair nearby runWithDriver failed: %v", err)
		}
	}

	// Verify an unsupported driver returns ErrUnsupported cleanly.
	if err := offerArgs.runWithDriver(ctx, le, wifiaware.NewDefaultDriver(le), ""); err == nil || !errors.Is(err, wifiaware.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported from default stub driver, got: %v", err)
	}
}

// TestPairNearbySkiffOSBootstrapWiring verifies that the SkiffOS opt-in
// interactive Wi-Fi Aware bootstrap config produces CLI flags that parse
// cleanly in "spacewave pair nearby" and connect to an offering nearby peer.
func TestPairNearbySkiffOSBootstrapWiring(t *testing.T) {
	// Build an enabled SkiffOS bootstrap config and obtain its CLI arguments.
	cfg := os_skiff_wifiaware.DefaultBootstrapConfig()
	cfg.Enabled = true
	cfg.Timeout = 5 * time.Second
	cliArgs, err := cfg.CLIArgs()
	if err != nil {
		t.Fatalf("BootstrapConfig.CLIArgs failed: %v", err)
	}

	// Parse those exact flags through the real "pair nearby" CLI flag definitions.
	parsed := &pairNearbyArgs{}
	ran := false
	app := &cli.App{
		Commands: []*cli.Command{
			{
				Name: "pair",
				Subcommands: []*cli.Command{
					{
						Name:  "nearby",
						Flags: parsed.BuildFlags(),
						Action: func(_ *cli.Context) error {
							ran = true
							return nil
						},
					},
				},
			},
		},
	}
	if err := app.Run(append([]string{"spacewave"}, cliArgs...)); err != nil {
		t.Fatalf("parse SkiffOS bootstrap CLI args %v: %v", cliArgs, err)
	}
	if !ran || !parsed.join || !parsed.yes || parsed.statePath != cfg.StatePath || parsed.timeout != cfg.Timeout {
		t.Fatalf("unexpected parsed SkiffOS bootstrap flags: ran=%v args=%+v", ran, parsed)
	}

	// Exercise the parsed SkiffOS board join args against an offering peer over SimRadio.
	radio := wifiaware.NewSimRadio()
	drvOffer := radio.NewDriver("operator-laptop")
	drvBoard := radio.NewDriver("skiffos-board")
	t.Cleanup(func() {
		_ = drvOffer.Close()
		_ = drvBoard.Close()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Run offer (operator) and join (SkiffOS board) concurrently and verify both succeed.
	offerArgs := &pairNearbyArgs{yes: true, timeout: 5 * time.Second}
	errCh := make(chan error, 2)
	go func() { errCh <- offerArgs.runWithDriver(ctx, le, drvOffer, "json") }()
	go func() { errCh <- parsed.runWithDriver(ctx, le, drvBoard, "json") }()
	for range 2 {
		if err := <-errCh; err != nil {
			t.Fatalf("SkiffOS bootstrap nearby pairing failed: %v", err)
		}
	}
}
