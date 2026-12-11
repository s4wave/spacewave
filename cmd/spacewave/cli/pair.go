//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	"github.com/sirupsen/logrus"
	"golang.org/x/term"
)

// pairNearbyArgs holds the flags for "spacewave pair nearby".
type pairNearbyArgs struct {
	statePath  string
	sessionIdx uint
	join       bool
	yes        bool
	timeout    time.Duration
}

// newPairCommand builds the top-level "spacewave pair" command tree.
func newPairCommand(_ func() cli_entrypoint.CliBus) *cli.Command {
	return &cli.Command{
		Name:  "pair",
		Usage: "pair another device with this account",
		Subcommands: []*cli.Command{
			newPairNearbyCommand(),
		},
	}
}

// newPairNearbyCommand builds "spacewave pair nearby" for relay-free Wi-Fi Aware pairing.
func newPairNearbyCommand() *cli.Command {
	args := &pairNearbyArgs{}
	return &cli.Command{
		Name:   "nearby",
		Usage:  "pair directly with a nearby device over Wi-Fi Aware without a cloud relay",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}

// BuildFlags returns the CLI flags for "spacewave pair nearby".
func (a *pairNearbyArgs) BuildFlags() []cli.Flag {
	return append(
		clientFlags(&a.statePath, &a.sessionIdx),
		&cli.BoolFlag{
			Name:        "join",
			Usage:       "join an account offered by a nearby device instead of offering this session's account",
			Destination: &a.join,
		},
		&cli.BoolFlag{
			Name:        "yes",
			Aliases:     []string{"y"},
			Usage:       "approve without prompting in a non-interactive terminal",
			Destination: &a.yes,
		},
		&cli.DurationFlag{
			Name:        "timeout",
			Usage:       "maximum time to keep the nearby pairing beacon active (capped at 10m)",
			Value:       wifiaware.PairingBeaconTimeout,
			Destination: &a.timeout,
		},
	)
}

// Run checks Wi-Fi Aware support and runs the explicit nearby pairing beacon.
func (a *pairNearbyArgs) Run(c *cli.Context) error {
	// Reject non-interactive runs unless --yes is passed.
	if !a.yes && !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("pass --yes, or run in an interactive terminal")
	}

	// Enforce the 10-minute upper bound on explicit pairing beacons.
	if a.timeout <= 0 || a.timeout > wifiaware.PairingBeaconTimeout {
		return errors.Errorf("timeout must be between 1s and %s", wifiaware.PairingBeaconTimeout)
	}

	// Probe the platform Wi-Fi Aware driver before starting the pairing beacon.
	le := logrus.NewEntry(logrus.StandardLogger())
	drv := wifiaware.NewDefaultDriver(le)
	defer func() { _ = drv.Close() }()
	return a.runWithDriver(c.Context, le, drv, c.String("output"))
}

// runWithDriver runs the nearby pairing beacon against drv and reports the
// established PathLocal pairing peer.
func (a *pairNearbyArgs) runWithDriver(
	ctx context.Context,
	le *logrus.Entry,
	drv wifiaware.Driver,
	outputFormat string,
) error {
	// Verify Wi-Fi Aware hardware and OS support immediately.
	if err := drv.Available(ctx); err != nil {
		return errors.Wrap(err, "wi-fi aware nearby pairing unavailable")
	}

	// Generate an ephemeral pairing key when running standalone and start the
	// bounded Wi-Fi Aware pairing beacon.
	privKey, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		return errors.Wrap(err, "generate pairing identity key")
	}
	role := wifiaware.PairingRoleOffer
	if a.join {
		role = wifiaware.PairingRoleJoin
	}
	pl, err := wifiaware.RunPairingBeacon(ctx, le, wifiaware.PairingBeaconConfig{
		Driver:  drv,
		PrivKey: privKey,
		Role:    role,
		Timeout: a.timeout,
	})
	if err != nil {
		return errors.Wrap(err, "nearby pairing beacon")
	}
	defer pl.Release()

	// Confirm the link end to end before reporting or releasing it.
	if err := confirmPairingLink(ctx, pl.Link, a.join, a.timeout); err != nil {
		return errors.Wrap(err, "confirm nearby pairing link")
	}

	// Report the established nearby PathLocal pairing link.
	if outputFormat == "json" || outputFormat == "yaml" {
		return writePairingRecord(outputFormat, "nearby_connected", [][2]string{
			{"remotePeerId", pl.RemotePeerID.String()},
			{"path", "local"},
		}, nil, false)
	}
	fmt.Fprintf(os.Stdout, "Connected to nearby peer %s over Wi-Fi Aware (PathLocal).\n", pl.RemotePeerID.String())
	return nil
}

// confirmPairingLink exchanges one byte over a stream so both sides hold the
// link before either reports it. The dialer's QUIC handshake finishes before
// the listener accepts the session, so a joiner that released its transport as
// soon as its dial returned could close the session before the offerer saw it,
// leaving the offerer waiting until its beacon timed out.
//
// The joiner (dialer) opens a stream, writes one byte, and waits for the
// offerer's reply before releasing. The offerer accepts the stream, replies,
// and then holds the link until the joiner closes it, so its reply is never
// discarded by its own release. timeout bounds the whole exchange; closing the
// link when ctx ends unblocks AcceptStream.
func confirmPairingLink(ctx context.Context, lnk link.Link, join bool, timeout time.Duration) error {
	// Bound the exchange and unblock pending calls when it ends.
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = lnk.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()

	// The joiner sends the probe and waits for the reply.
	buf := make([]byte, 1)
	if join {
		strm, err := lnk.OpenStream(stream.OpenOpts{})
		if err != nil {
			return errors.Wrap(err, "open confirm stream")
		}
		defer strm.Close()
		_ = strm.SetDeadline(deadline)
		if _, err := strm.Write(buf); err != nil {
			return errors.Wrap(err, "write confirm probe")
		}
		if _, err := io.ReadFull(strm, buf); err != nil {
			return errors.Wrap(err, "read confirm reply")
		}
		return nil
	}

	// The offerer answers the probe, then waits for the joiner to close.
	strm, _, err := lnk.AcceptStream()
	if err != nil {
		return errors.Wrap(err, "accept confirm stream")
	}
	defer strm.Close()
	_ = strm.SetDeadline(deadline)
	if _, err := io.ReadFull(strm, buf); err != nil {
		return errors.Wrap(err, "read confirm probe")
	}
	if _, err := strm.Write(buf); err != nil {
		return errors.Wrap(err, "write confirm reply")
	}

	// Any end of the stream here means the joiner has the reply or is gone;
	// either way the offerer's side of the exchange is complete.
	_, _ = strm.Read(buf)
	return nil
}
