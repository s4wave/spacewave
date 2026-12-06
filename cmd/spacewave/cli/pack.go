//go:build !js

package spacewave_cli

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	sobject_pack "github.com/s4wave/spacewave/core/sobject/pack"
	"github.com/s4wave/spacewave/net/peer"
)

// newPackCommand builds the `spacewave pack` command group for air-gapped
// encrypted sneakernet pack export and import.
func newPackCommand() *cli.Command {
	return &cli.Command{
		Name:  "pack",
		Usage: "export and import encrypted sneakernet packs for air-gapped Spaces",
		Subcommands: []*cli.Command{
			newPackExportCommand(),
			newPackImportCommand(),
		},
	}
}

// newPackExportCommand builds `spacewave pack export --space <id> [--since <ref>] --out <path>`.
func newPackExportCommand() *cli.Command {
	var (
		spaceID  string
		sinceRef string
		outPath  string
		storeDir string
	)
	return &cli.Command{
		Name:  "export",
		Usage: "stream missing encrypted blocks and signed operations into a sneakernet pack",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "space",
				Usage:       "Space SharedObject ID to export",
				Required:    true,
				Destination: &spaceID,
			},
			&cli.StringFlag{
				Name:        "since",
				Usage:       "optional receiver frontier ref (hex config hash or blocks:<hex,...>) for incremental export",
				Destination: &sinceRef,
			},
			&cli.StringFlag{
				Name:        "out",
				Usage:       "output path for the encrypted pack archive",
				Required:    true,
				Destination: &outPath,
			},
			&cli.StringFlag{
				Name:        "store",
				Usage:       "local air-gapped pack store directory (defaults to Spacewave data dir)",
				Destination: &storeDir,
			},
		},
		Action: func(c *cli.Context) error {
			// Open the local air-gapped store with zero network transports.
			dir, err := resolvePackStoreDir(storeDir)
			if err != nil {
				return err
			}
			store, err := sobject_pack.OpenFilePackStore(c.Context, dir, spaceID, "")
			if err != nil {
				return err
			}

			// Open a sibling temporary file for streaming the pack archive.
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				return errors.Wrap(err, "create pack output directory")
			}
			tmpPath := outPath + ".tmp"
			f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return errors.Wrap(err, "open pack output file")
			}

			// Stream the pack and atomically rename into place on success.
			res, exportErr := sobject_pack.ExportPack(c.Context, store, sobject_pack.ExportOptions{
				SinceRef: sinceRef,
			}, f)
			closeErr := f.Close()
			if exportErr != nil {
				_ = os.Remove(tmpPath)
				return exportErr
			}
			if closeErr != nil {
				_ = os.Remove(tmpPath)
				return errors.Wrap(closeErr, "close pack output file")
			}
			if err := os.Rename(tmpPath, outPath); err != nil {
				_ = os.Remove(tmpPath)
				return errors.Wrap(err, "finalize pack output file")
			}

			// Print the exported pack summary.
			_, err = fmt.Fprintf(
				c.App.Writer,
				"exported Space %s to %s (blocks=%d ops=%d seqno=%d head=%s bytes=%d)\n",
				spaceID,
				outPath,
				res.Manifest.GetBlockCount(),
				res.Manifest.GetOpCount(),
				res.Manifest.GetHeadConfigSeqno(),
				hex.EncodeToString(res.Manifest.GetHeadConfigHash()),
				res.BytesWritten,
			)
			return err
		},
	}
}

// newPackImportCommand builds `spacewave pack import --space <id> --in <path>`.
func newPackImportCommand() *cli.Command {
	var (
		spaceID  string
		inPath   string
		storeDir string
		peerStr  string
	)
	return &cli.Command{
		Name:  "import",
		Usage: "verify and import an encrypted sneakernet pack into a local Space",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "space",
				Usage:       "Space SharedObject ID to import into",
				Required:    true,
				Destination: &spaceID,
			},
			&cli.StringFlag{
				Name:        "in",
				Usage:       "input path of the encrypted pack archive",
				Required:    true,
				Destination: &inPath,
			},
			&cli.StringFlag{
				Name:        "store",
				Usage:       "local air-gapped pack store directory (defaults to Spacewave data dir)",
				Destination: &storeDir,
			},
			&cli.StringFlag{
				Name:        "peer",
				Usage:       "optional local peer ID for snapshot import verification",
				Destination: &peerStr,
			},
		},
		Action: func(c *cli.Context) error {
			// Resolve the local store and optional peer identity.
			dir, err := resolvePackStoreDir(storeDir)
			if err != nil {
				return err
			}
			var localPeer peer.ID
			if peerStr != "" {
				localPeer, err = peer.IDB58Decode(peerStr)
				if err != nil {
					return errors.Wrap(err, "parse --peer")
				}
			}
			store, err := sobject_pack.OpenFilePackStore(c.Context, dir, spaceID, localPeer)
			if err != nil {
				return err
			}

			// Open the pack archive for streaming random-access reads.
			f, err := os.Open(inPath)
			if err != nil {
				return errors.Wrap(err, "open pack input file")
			}
			defer func() { _ = f.Close() }()
			info, err := f.Stat()
			if err != nil {
				return errors.Wrap(err, "stat pack input file")
			}

			// Verify every block and signature and commit atomically through SOHost.
			res, err := sobject_pack.ImportPack(c.Context, store, f, uint64(info.Size()), sobject_pack.ImportOptions{ //nolint:gosec // file size is non-negative
				ExpectedSpaceID: spaceID,
			})
			if err != nil {
				return err
			}

			// Print the imported pack summary.
			_, err = fmt.Fprintf(
				c.App.Writer,
				"imported Space %s from %s (blocks=%d ops=%d seqno=%d head=%s)\n",
				spaceID,
				inPath,
				res.BlocksImported,
				res.OpsInState,
				res.Manifest.GetHeadConfigSeqno(),
				hex.EncodeToString(res.Manifest.GetHeadConfigHash()),
			)
			return err
		},
	}
}

// resolvePackStoreDir returns storeDir when set, or a default path under the
// user's config directory.
func resolvePackStoreDir(storeDir string) (string, error) {
	if storeDir != "" {
		return storeDir, nil
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", errors.Wrap(err, "resolve default pack store directory")
	}
	return filepath.Join(cfgDir, "spacewave", "packs"), nil
}
