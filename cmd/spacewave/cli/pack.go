//go:build !js

package spacewave_cli

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_pack "github.com/s4wave/spacewave/core/sobject/pack"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

// newPackCommand builds the `spacewave pack` command group for air-gapped
// encrypted sneakernet pack export and import.
func newPackCommand() *cli.Command {
	return &cli.Command{
		Name:  "pack",
		Usage: "export and import encrypted sneakernet packs for air-gapped Spaces",
		Subcommands: []*cli.Command{
			newPackInitCommand(),
			newPackStageCommand(),
			newPackStatusCommand(),
			newPackExportCommand(),
			newPackImportCommand(),
		},
	}
}

// newPackInitCommand builds `spacewave pack init --space <id> [--store <dir>] [--copy-genesis-to <dir>]`.
func newPackInitCommand() *cli.Command {
	var (
		spaceID     string
		storeDir    string
		copyGenesis string
	)
	return &cli.Command{
		Name:  "init",
		Usage: "initialize a local air-gapped Space genesis for sneakernet pack testing",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "space",
				Usage:       "Space SharedObject ID to initialize",
				Required:    true,
				Destination: &spaceID,
			},
			&cli.StringFlag{
				Name:        "store",
				Usage:       "local air-gapped pack store directory (defaults to Spacewave data dir)",
				Destination: &storeDir,
			},
			&cli.StringFlag{
				Name:        "copy-genesis-to",
				Usage:       "optional second air-gapped pack store directory to seed with the same trusted genesis",
				Destination: &copyGenesis,
			},
		},
		Action: func(c *cli.Context) error {
			// Generate a fresh peer identity for the Space genesis.
			dir, err := resolvePackStoreDir(storeDir)
			if err != nil {
				return err
			}
			priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
			if err != nil {
				return errors.Wrap(err, "generate genesis peer key")
			}
			peerID, err := peer.IDFromPrivateKey(priv)
			if err != nil {
				return errors.Wrap(err, "derive genesis peer ID")
			}

			// Build the initial encrypted genesis Space state.
			sfs := block_transform.NewStepFactorySet()
			sfs.AddStepFactory(transform_blockenc.NewStepFactory())
			genesis, change, err := sobject.BuildGenesisSOState(nil, sfs, spaceID, priv, []byte(spaceID+"-genesis"))
			if err != nil {
				return errors.Wrap(err, "build genesis Space state")
			}

			// Seed the primary store and optional replica store with the genesis state.
			store, err := sobject_pack.OpenFilePackStore(c.Context, dir, spaceID, peerID)
			if err != nil {
				return err
			}
			if err := store.SeedState(genesis, change); err != nil {
				return err
			}
			if err := writePackStorePeerID(dir, spaceID, peerID); err != nil {
				return err
			}
			if copyGenesis != "" {
				replica, err := sobject_pack.OpenFilePackStore(c.Context, copyGenesis, spaceID, peerID)
				if err != nil {
					return err
				}
				if err := replica.SeedState(genesis.Clone(), change); err != nil {
					return err
				}
				if err := writePackStorePeerID(copyGenesis, spaceID, peerID); err != nil {
					return err
				}
			}

			// Print the initialized Space identity and genesis head.
			_, err = fmt.Fprintf(
				c.App.Writer,
				"initialized Space %s in %s (peer=%s seqno=%d head=%s)\n",
				spaceID,
				dir,
				peerID.String(),
				genesis.GetConfig().GetConfigChainSeqno(),
				hex.EncodeToString(genesis.GetConfig().GetConfigChainHash()),
			)
			return err
		},
	}
}

// newPackStageCommand builds `spacewave pack stage --space <id> [--store <dir>] (--file <path> | --text <string>)`.
func newPackStageCommand() *cli.Command {
	var (
		spaceID  string
		storeDir string
		filePath string
		textData string
	)
	return &cli.Command{
		Name:  "stage",
		Usage: "stage a content-addressed block into a local air-gapped pack store",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "space",
				Usage:       "Space SharedObject ID to stage a block into",
				Required:    true,
				Destination: &spaceID,
			},
			&cli.StringFlag{
				Name:        "store",
				Usage:       "local air-gapped pack store directory (defaults to Spacewave data dir)",
				Destination: &storeDir,
			},
			&cli.StringFlag{
				Name:        "file",
				Usage:       "path to a file whose bytes will be staged as one block",
				Destination: &filePath,
			},
			&cli.StringFlag{
				Name:        "text",
				Usage:       "inline text payload to stage as one block",
				Destination: &textData,
			},
		},
		Action: func(c *cli.Context) error {
			// Read the payload bytes from either --file or --text.
			if (filePath == "") == (textData == "") {
				return errors.New("specify exactly one of --file or --text")
			}
			var payload []byte
			if filePath != "" {
				raw, err := os.ReadFile(filePath)
				if err != nil {
					return errors.Wrap(err, "read --file")
				}
				payload = raw
			} else {
				payload = []byte(textData)
			}

			// Hash and stage the verified block in the local store.
			dir, err := resolvePackStoreDir(storeDir)
			if err != nil {
				return err
			}
			store, err := sobject_pack.OpenFilePackStore(c.Context, dir, spaceID, "")
			if err != nil {
				return err
			}
			h, err := hash.Sum(hash.HashType_HashType_SHA256, payload)
			if err != nil {
				return errors.Wrap(err, "hash block payload")
			}
			if err := store.StageBlock(c.Context, block.NewBlockRef(h), &block.StoredBlock{Data: payload}); err != nil {
				return err
			}

			// Print the staged block key hex for incremental --since filtering.
			keyHex := hex.EncodeToString(packfile.BlockKey(h))
			_, err = fmt.Fprintf(
				c.App.Writer,
				"staged block in Space %s (key=%s bytes=%d)\n",
				spaceID,
				keyHex,
				len(payload),
			)
			return err
		},
	}
}

// newPackStatusCommand builds `spacewave pack status --space <id> [--store <dir>]`.
func newPackStatusCommand() *cli.Command {
	var (
		spaceID  string
		storeDir string
	)
	return &cli.Command{
		Name:  "status",
		Usage: "inspect the current Space state and staged blocks in a local air-gapped pack store",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "space",
				Usage:       "Space SharedObject ID to inspect",
				Required:    true,
				Destination: &spaceID,
			},
			&cli.StringFlag{
				Name:        "store",
				Usage:       "local air-gapped pack store directory (defaults to Spacewave data dir)",
				Destination: &storeDir,
			},
		},
		Action: func(c *cli.Context) error {
			// Open the local store and load its current verified Space state.
			dir, err := resolvePackStoreDir(storeDir)
			if err != nil {
				return err
			}
			store, err := sobject_pack.OpenFilePackStore(c.Context, dir, spaceID, "")
			if err != nil {
				return err
			}
			state, err := store.GetSOState(c.Context)
			if err != nil {
				return err
			}

			// Stream and verify every stored block to report count and frontier keys.
			var keys []string
			err = store.StreamBlocks(c.Context, "", func(h *hash.Hash, _ *block.StoredBlock) error {
				keys = append(keys, hex.EncodeToString(packfile.BlockKey(h)))
				return nil
			})
			if err != nil {
				return err
			}
			slices.Sort(keys)

			// Print the Space head summary and optional block frontier list.
			if _, err := fmt.Fprintf(
				c.App.Writer,
				"Space %s (seqno=%d head=%s ops=%d blocks=%d)\n",
				spaceID,
				state.GetConfig().GetConfigChainSeqno(),
				hex.EncodeToString(state.GetConfig().GetConfigChainHash()),
				len(state.GetOps()),
				len(keys),
			); err != nil {
				return err
			}
			if len(keys) > 0 {
				_, err = fmt.Fprintf(c.App.Writer, "blocks:%s\n", strings.Join(keys, ","))
			}
			return err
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
			// Resolve the local store and peer identity (flag or persisted peer.id).
			dir, err := resolvePackStoreDir(storeDir)
			if err != nil {
				return err
			}
			localPeer, err := resolvePackImportPeerID(dir, spaceID, peerStr)
			if err != nil {
				return err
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

// writePackStorePeerID persists the Space's local peer ID alongside state.pb.
func writePackStorePeerID(storeDir, spaceID string, peerID peer.ID) error {
	path := filepath.Join(storeDir, "spaces", spaceID, "peer.id")
	if err := os.WriteFile(path, []byte(peerID.String()+"\n"), 0o600); err != nil {
		return errors.Wrap(err, "persist pack store peer ID")
	}
	return nil
}

// resolvePackImportPeerID resolves --peer or falls back to the store's peer.id file.
func resolvePackImportPeerID(storeDir, spaceID, peerStr string) (peer.ID, error) {
	// Fall back to the persisted peer.id file when --peer was omitted.
	if peerStr == "" {
		raw, err := os.ReadFile(filepath.Join(storeDir, "spaces", spaceID, "peer.id"))
		if err != nil && !os.IsNotExist(err) {
			return "", errors.Wrap(err, "read pack store peer ID")
		}
		peerStr = strings.TrimSpace(string(raw))
	}
	if peerStr == "" {
		return "", nil
	}

	// Decode the base58 peer ID.
	localPeer, err := peer.IDB58Decode(peerStr)
	if err != nil {
		return "", errors.Wrap(err, "parse --peer")
	}
	return localPeer, nil
}
