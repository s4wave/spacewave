//go:build !js

package spacewave_cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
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
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

const cliPackUploadChunkSize = 64 * 1024

// newPackCommand builds the `spacewave pack` command group for encrypted
// sneakernet pack export and import against live `spacewave serve` Spaces
// (default) or standalone air-gapped `--store` directories.
func newPackCommand() *cli.Command {
	var statePath string
	var sessionIdx uint
	return &cli.Command{
		Name:  "pack",
		Usage: "export and import encrypted sneakernet packs for Spaces",
		Flags: clientFlags(&statePath, &sessionIdx),
		Subcommands: []*cli.Command{
			newPackExportCommand(&statePath, &sessionIdx),
			newPackImportCommand(&statePath, &sessionIdx),
			newPackStatusCommand(&statePath, &sessionIdx),
			newPackInspectCommand(),
			newPackInitCommand(),
			newPackStageCommand(),
		},
	}
}

// newPackExportCommand builds `spacewave pack export [<space>] [<out.swpack>]`.
func newPackExportCommand(statePath *string, sessionIdx *uint) *cli.Command {
	var (
		spaceArg  string
		sinceRef  string
		sincePack string
		outPath   string
		storeDir  string
	)
	return &cli.Command{
		Name:      "export",
		Usage:     "stream missing encrypted blocks and signed operations into a sneakernet pack",
		ArgsUsage: "[<space>] [<out.swpack>]",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "space",
				Usage:       "Space name or ID to export (auto-detected if only one Space)",
				EnvVars:     []string{"SPACEWAVE_SPACE"},
				Destination: &spaceArg,
			},
			&cli.StringFlag{
				Name:        "since",
				Usage:       "optional receiver frontier ref (hex config hash or blocks:<hex,...>) for incremental export",
				Destination: &sinceRef,
			},
			&cli.StringFlag{
				Name:        "since-pack",
				Usage:       "optional previous .swpack file whose blocks and head become the incremental --since frontier",
				Destination: &sincePack,
			},
			&cli.StringFlag{
				Name:        "out",
				Aliases:     []string{"o"},
				Usage:       "output path for the encrypted pack archive (defaults to <space-id>.swpack)",
				Destination: &outPath,
			},
			&cli.StringFlag{
				Name:        "store",
				Usage:       "use a standalone air-gapped pack store directory instead of live spacewave serve",
				Destination: &storeDir,
			},
		},
		Action: func(c *cli.Context) error {
			// Resolve positional shortcuts and optional --since-pack frontier.
			resolvedSpace, resolvedOut, err := parsePackExportArgs(c, spaceArg, outPath)
			if err != nil {
				return err
			}
			effectiveSince, err := resolveSinceRef(c.Context, sinceRef, sincePack)
			if err != nil {
				return err
			}

			// Dispatch to standalone FilePackStore when --store is set, else live spacewave serve.
			if storeDir != "" {
				return runFilePackExport(c, storeDir, resolvedSpace, effectiveSince, resolvedOut)
			}
			return runDaemonPackExport(c, *statePath, *sessionIdx, resolvedSpace, effectiveSince, resolvedOut)
		},
	}
}

// runDaemonPackExport streams a sneakernet pack from a live `spacewave serve` Space.
func runDaemonPackExport(
	c *cli.Context,
	statePath string,
	sessionIdx uint,
	spaceArg string,
	sinceRef string,
	outPath string,
) error {
	// Connect to the running daemon and mount the target Space.
	ctx := c.Context
	return withDaemonSession(ctx, c, statePath, sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
		// Resolve the Space ID, default output path, and mount the Space service.
		spaceID, err := client.resolveSpaceID(ctx, sess, spaceArg)
		if err != nil {
			return err
		}
		if outPath == "" {
			outPath = spaceID + ".swpack"
		}
		spaceSvc, relSpace, err := client.mountSpace(ctx, sess, spaceID)
		if err != nil {
			return err
		}
		defer relSpace()

		// Open a sibling temp file and stream pack chunks straight to disk.
		f, tmpPath, err := openPackOutputTemp(outPath)
		if err != nil {
			return err
		}
		strm, err := spaceSvc.ExportSneakernetPack(ctx, &s4wave_space.ExportSneakernetPackRequest{
			SinceRef: sinceRef,
		})
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmpPath)
			return err
		}

		// Receive all archive chunks and the final verified manifest frame.
		manifest, bytesWritten, recvErr := receiveDaemonPackStream(strm, f)
		if err := finalizePackOutputFile(f, tmpPath, outPath, recvErr); err != nil {
			return err
		}

		// Print the exported pack summary.
		return printPackExportSummary(c.App.Writer, spaceID, outPath, manifest, bytesWritten)
	})
}

// receiveDaemonPackStream writes every chunk from strm into f and returns the final manifest.
func receiveDaemonPackStream(
	strm s4wave_space.SRPCSpaceResourceService_ExportSneakernetPackClient,
	f *os.File,
) (*sobject.SOSneakernetPackManifest, uint64, error) {
	// Stream chunks sequentially until EOF.
	var (
		manifest     *sobject.SOSneakernetPackManifest
		bytesWritten uint64
	)
	for {
		msg, err := strm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, errors.Wrap(err, "receive sneakernet pack stream")
		}
		if chunk := msg.GetChunk(); len(chunk) > 0 {
			if _, werr := f.Write(chunk); werr != nil {
				return nil, 0, errors.Wrap(werr, "write sneakernet pack output")
			}
		}
		if msg.GetManifest().SizeVT() != 0 {
			manifest = msg.GetManifest()
			bytesWritten = msg.GetBytesWritten()
		}
	}
	if manifest == nil {
		return nil, 0, errors.New("daemon stream ended without pack manifest")
	}
	return manifest, bytesWritten, nil
}

// runFilePackExport streams a sneakernet pack from a standalone FilePackStore.
func runFilePackExport(
	c *cli.Context,
	storeDir string,
	spaceID string,
	sinceRef string,
	outPath string,
) error {
	// Require a Space ID when exporting from a standalone FilePackStore.
	if spaceID == "" {
		return errors.New("--space (or positional <space>) is required with --store")
	}
	if outPath == "" {
		outPath = spaceID + ".swpack"
	}
	store, err := sobject_pack.OpenFilePackStore(c.Context, storeDir, spaceID, "")
	if err != nil {
		return err
	}

	// Stream the pack into a sibling temp file and atomically rename on success.
	f, tmpPath, err := openPackOutputTemp(outPath)
	if err != nil {
		return err
	}
	res, exportErr := sobject_pack.ExportPack(c.Context, store, sobject_pack.ExportOptions{
		SinceRef: sinceRef,
	}, f)
	if err := finalizePackOutputFile(f, tmpPath, outPath, exportErr); err != nil {
		return err
	}
	return printPackExportSummary(c.App.Writer, spaceID, outPath, res.Manifest, res.BytesWritten)
}

// newPackImportCommand builds `spacewave pack import [<space>] <in.swpack>`.
func newPackImportCommand(statePath *string, sessionIdx *uint) *cli.Command {
	var (
		spaceArg string
		inPath   string
		storeDir string
		peerStr  string
	)
	return &cli.Command{
		Name:      "import",
		Usage:     "verify and import an encrypted sneakernet pack into a Space",
		ArgsUsage: "[<space>] <in.swpack>",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "space",
				Usage:       "Space name or ID to import into (defaults to Space ID inside the pack manifest)",
				EnvVars:     []string{"SPACEWAVE_SPACE"},
				Destination: &spaceArg,
			},
			&cli.StringFlag{
				Name:        "in",
				Aliases:     []string{"i"},
				Usage:       "input path of the encrypted pack archive",
				Destination: &inPath,
			},
			&cli.StringFlag{
				Name:        "store",
				Usage:       "use a standalone air-gapped pack store directory instead of live spacewave serve",
				Destination: &storeDir,
			},
			&cli.StringFlag{
				Name:        "peer",
				Usage:       "optional local peer ID for standalone --store snapshot verification",
				Destination: &peerStr,
			},
		},
		Action: func(c *cli.Context) error {
			// Resolve positional shortcuts and auto-detect Space ID from the pack manifest when omitted.
			resolvedSpace, resolvedIn, err := parsePackImportArgs(c, spaceArg, inPath)
			if err != nil {
				return err
			}
			if resolvedSpace == "" {
				inspected, err := inspectPackFile(c.Context, resolvedIn)
				if err != nil {
					return err
				}
				resolvedSpace = inspected.Manifest.GetSharedObjectId()
			}

			// Dispatch to standalone FilePackStore when --store is set, else live spacewave serve.
			if storeDir != "" {
				return runFilePackImport(c, storeDir, resolvedSpace, peerStr, resolvedIn)
			}
			return runDaemonPackImport(c, *statePath, *sessionIdx, resolvedSpace, resolvedIn)
		},
	}
}

// runDaemonPackImport streams an untrusted .swpack archive into a live `spacewave serve` Space.
func runDaemonPackImport(
	c *cli.Context,
	statePath string,
	sessionIdx uint,
	spaceArg string,
	inPath string,
) error {
	// Open the local pack file before opening a daemon stream.
	f, err := os.Open(inPath)
	if err != nil {
		return errors.Wrap(err, "open pack input file")
	}
	defer func() { _ = f.Close() }()

	// Connect to the running daemon, mount the Space, and stream chunks.
	ctx := c.Context
	return withDaemonSession(ctx, c, statePath, sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
		// Resolve the target Space ID and mount its SpaceResourceService.
		spaceID, err := client.resolveSpaceID(ctx, sess, spaceArg)
		if err != nil {
			return err
		}
		spaceSvc, relSpace, err := client.mountSpace(ctx, sess, spaceID)
		if err != nil {
			return err
		}
		defer relSpace()

		// Stream the pack archive in fixed-size chunks and await verification.
		strm, err := spaceSvc.ImportSneakernetPack(ctx)
		if err != nil {
			return err
		}
		if err := sendDaemonPackStream(strm, f); err != nil {
			return err
		}
		resp, err := strm.CloseAndRecv()
		if err != nil {
			return err
		}

		// Print the verified import summary.
		return printPackImportSummary(
			c.App.Writer,
			spaceID,
			inPath,
			resp.GetManifest(),
			resp.GetBlocksImported(),
			resp.GetOpsInState(),
		)
	})
}

// sendDaemonPackStream streams f into strm in cliPackUploadChunkSize chunks.
func sendDaemonPackStream(
	strm s4wave_space.SRPCSpaceResourceService_ImportSneakernetPackClient,
	f *os.File,
) error {
	// Read and send chunks until EOF.
	buf := make([]byte, cliPackUploadChunkSize)
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			if err := strm.Send(&s4wave_space.ImportSneakernetPackRequest{Chunk: chunk}); err != nil {
				return errors.Wrap(err, "send sneakernet pack chunk")
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return errors.Wrap(rerr, "read sneakernet pack input")
		}
	}
}

// runFilePackImport verifies and imports a .swpack archive into a standalone FilePackStore.
func runFilePackImport(
	c *cli.Context,
	storeDir string,
	spaceID string,
	peerStr string,
	inPath string,
) error {
	// Resolve peer identity and open the standalone store.
	localPeer, err := resolvePackImportPeerID(storeDir, spaceID, peerStr)
	if err != nil {
		return err
	}
	store, err := sobject_pack.OpenFilePackStore(c.Context, storeDir, spaceID, localPeer)
	if err != nil {
		return err
	}

	// Open the pack archive for random-access streaming verification.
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
	return printPackImportSummary(c.App.Writer, spaceID, inPath, res.Manifest, res.BlocksImported, res.OpsInState)
}

// newPackStatusCommand builds `spacewave pack status [<space>]`.
func newPackStatusCommand(statePath *string, sessionIdx *uint) *cli.Command {
	var (
		spaceArg string
		storeDir string
	)
	return &cli.Command{
		Name:      "status",
		Usage:     "inspect a Space's current state and block frontier for incremental pack export",
		ArgsUsage: "[<space>]",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "space",
				Usage:       "Space name or ID to inspect (auto-detected if only one Space)",
				EnvVars:     []string{"SPACEWAVE_SPACE"},
				Destination: &spaceArg,
			},
			&cli.StringFlag{
				Name:        "store",
				Usage:       "use a standalone air-gapped pack store directory instead of live spacewave serve",
				Destination: &storeDir,
			},
		},
		Action: func(c *cli.Context) error {
			// Accept positional <space> when --space is not set.
			if spaceArg == "" && c.NArg() > 0 {
				spaceArg = c.Args().First()
			}
			if storeDir != "" {
				return runFilePackStatus(c, storeDir, spaceArg)
			}
			return runDaemonPackStatus(c, *statePath, *sessionIdx, spaceArg)
		},
	}
}

// runDaemonPackStatus queries GetSneakernetPackStatus on a live `spacewave serve` Space.
func runDaemonPackStatus(c *cli.Context, statePath string, sessionIdx uint, spaceArg string) error {
	// Connect to the running daemon and query the Space's pack status.
	ctx := c.Context
	return withDaemonSession(ctx, c, statePath, sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
		// Resolve the target Space ID, mount it, and fetch its pack frontier.
		spaceID, err := client.resolveSpaceID(ctx, sess, spaceArg)
		if err != nil {
			return err
		}
		spaceSvc, relSpace, err := client.mountSpace(ctx, sess, spaceID)
		if err != nil {
			return err
		}
		defer relSpace()
		resp, err := spaceSvc.GetSneakernetPackStatus(ctx, &s4wave_space.GetSneakernetPackStatusRequest{})
		if err != nil {
			return err
		}

		// Print the Space head summary and optional frontier line.
		return printPackStatusSummary(
			c.App.Writer,
			resp.GetSharedObjectId(),
			resp.GetConfigChainSeqno(),
			resp.GetHeadConfigHash(),
			resp.GetOpCount(),
			resp.GetBlockCount(),
			resp.GetFrontierRef(),
		)
	})
}

// runFilePackStatus inspects a Space in a standalone FilePackStore.
func runFilePackStatus(c *cli.Context, storeDir, spaceID string) error {
	// Open the standalone store and load its current verified Space state.
	if spaceID == "" {
		return errors.New("--space (or positional <space>) is required with --store")
	}
	store, err := sobject_pack.OpenFilePackStore(c.Context, storeDir, spaceID, "")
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
	var frontier string
	if len(keys) > 0 {
		frontier = "blocks:" + strings.Join(keys, ",")
	}
	return printPackStatusSummary(
		c.App.Writer,
		spaceID,
		state.GetConfig().GetConfigChainSeqno(),
		state.GetConfig().GetConfigChainHash(),
		uint64(len(state.GetOps())),
		uint64(len(keys)),
		frontier,
	)
}

// newPackInspectCommand builds `spacewave pack inspect <file.swpack>`.
func newPackInspectCommand() *cli.Command {
	return &cli.Command{
		Name:      "inspect",
		Usage:     "inspect a .swpack archive manifest offline without modifying any Space",
		ArgsUsage: "<file.swpack>",
		Action: func(c *cli.Context) error {
			// Require a single pack file path and inspect its manifest read-only.
			if c.NArg() != 1 {
				return errors.New("usage: spacewave pack inspect <file.swpack>")
			}
			path := c.Args().First()
			info, err := os.Stat(path)
			if err != nil {
				return errors.Wrap(err, "stat pack file")
			}
			res, err := inspectPackFile(c.Context, path)
			if err != nil {
				return err
			}

			// Print the manifest summary.
			m := res.Manifest
			_, err = fmt.Fprintf(
				c.App.Writer,
				"pack %s: space=%s seqno=%d head=%s blocks=%d ops=%d bytes=%d\n",
				path,
				m.GetSharedObjectId(),
				m.GetHeadConfigSeqno(),
				hex.EncodeToString(m.GetHeadConfigHash()),
				m.GetBlockCount(),
				m.GetOpCount(),
				info.Size(),
			)
			return err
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
		Usage: "initialize a standalone air-gapped Space genesis for sneakernet pack testing",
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
		Usage: "stage a content-addressed block into a standalone air-gapped pack store",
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

// parsePackExportArgs resolves positional `[<space>] [<out.swpack>]` shortcuts.
func parsePackExportArgs(c *cli.Context, spaceFlag, outFlag string) (string, string, error) {
	// Combine explicit flags with up to two positional arguments.
	args := c.Args().Slice()
	switch len(args) {
	case 0:
		return spaceFlag, outFlag, nil
	case 1:
		if outFlag == "" && looksLikePackPath(args[0]) {
			return spaceFlag, args[0], nil
		}
		if spaceFlag == "" {
			return args[0], outFlag, nil
		}
		if outFlag == "" {
			return spaceFlag, args[0], nil
		}
		return "", "", errors.New("unexpected positional argument")
	case 2:
		if spaceFlag == "" {
			spaceFlag = args[0]
		}
		if outFlag == "" {
			outFlag = args[1]
		}
		return spaceFlag, outFlag, nil
	default:
		return "", "", errors.New("usage: spacewave pack export [<space>] [<out.swpack>]")
	}
}

// parsePackImportArgs resolves positional `[<space>] <in.swpack>` shortcuts.
func parsePackImportArgs(c *cli.Context, spaceFlag, inFlag string) (string, string, error) {
	// Combine explicit flags with up to two positional arguments.
	args := c.Args().Slice()
	switch len(args) {
	case 0:
		if inFlag == "" {
			return "", "", errors.New("usage: spacewave pack import [<space>] <in.swpack>")
		}
		return spaceFlag, inFlag, nil
	case 1:
		if inFlag == "" {
			return spaceFlag, args[0], nil
		}
		if spaceFlag == "" {
			return args[0], inFlag, nil
		}
		return "", "", errors.New("unexpected positional argument")
	case 2:
		if spaceFlag == "" {
			spaceFlag = args[0]
		}
		if inFlag == "" {
			inFlag = args[1]
		}
		return spaceFlag, inFlag, nil
	default:
		return "", "", errors.New("usage: spacewave pack import [<space>] <in.swpack>")
	}
}

// looksLikePackPath reports whether arg looks like a file path rather than a Space name.
func looksLikePackPath(arg string) bool {
	return strings.HasSuffix(arg, ".swpack") || strings.Contains(arg, string(os.PathSeparator))
}

// resolveSinceRef expands --since-pack into a blocks:<keys> frontier when set.
func resolveSinceRef(ctx context.Context, sinceRef, sincePack string) (string, error) {
	// Prefer explicit --since unless --since-pack is supplied.
	if sincePack == "" {
		return sinceRef, nil
	}
	if sinceRef != "" {
		return "", errors.New("specify at most one of --since or --since-pack")
	}
	res, err := inspectPackFile(ctx, sincePack)
	if err != nil {
		return "", errors.Wrap(err, "inspect --since-pack")
	}
	if len(res.BlockKeys) > 0 {
		slices.Sort(res.BlockKeys)
		return "blocks:" + strings.Join(res.BlockKeys, ","), nil
	}
	return hex.EncodeToString(res.Manifest.GetHeadConfigHash()), nil
}

// inspectPackFile opens path and returns its manifest and block keys read-only.
func inspectPackFile(ctx context.Context, path string) (*sobject_pack.InspectResult, error) {
	// Open and stat the pack archive for random-access inspection.
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.Wrap(err, "open pack file")
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, errors.Wrap(err, "stat pack file")
	}
	return sobject_pack.InspectPack(ctx, f, uint64(info.Size())) //nolint:gosec // file size is non-negative
}

// openPackOutputTemp creates parent directories and opens a sibling .tmp file.
func openPackOutputTemp(outPath string) (*os.File, string, error) {
	// Create parent directories and open a private temporary sibling file.
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return nil, "", errors.Wrap(err, "create pack output directory")
	}
	tmpPath := outPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, "", errors.Wrap(err, "open pack output file")
	}
	return f, tmpPath, nil
}

// finalizePackOutputFile closes f and atomically renames tmpPath into outPath on success.
func finalizePackOutputFile(f *os.File, tmpPath, outPath string, writeErr error) error {
	// Clean up tmpPath if writing or closing failed.
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(tmpPath)
		return writeErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return errors.Wrap(closeErr, "close pack output file")
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return errors.Wrap(err, "finalize pack output file")
	}
	return nil
}

// printPackExportSummary writes the standard one-line pack export summary.
func printPackExportSummary(
	w io.Writer,
	spaceID string,
	outPath string,
	manifest *sobject.SOSneakernetPackManifest,
	bytesWritten uint64,
) error {
	_, err := fmt.Fprintf(
		w,
		"exported Space %s to %s (blocks=%d ops=%d seqno=%d head=%s bytes=%d)\n",
		spaceID,
		outPath,
		manifest.GetBlockCount(),
		manifest.GetOpCount(),
		manifest.GetHeadConfigSeqno(),
		hex.EncodeToString(manifest.GetHeadConfigHash()),
		bytesWritten,
	)
	return err
}

// printPackImportSummary writes the standard one-line pack import summary.
// It fails when the Space took fewer operations than the pack carries, so a
// partial import exits nonzero and the source is kept for a later pack.
func printPackImportSummary(
	w io.Writer,
	spaceID string,
	inPath string,
	manifest *sobject.SOSneakernetPackManifest,
	blocksImported uint64,
	opsInState uint64,
) error {
	// Print the summary.
	_, err := fmt.Fprintf(
		w,
		"imported Space %s from %s (blocks=%d ops=%d of %d seqno=%d head=%s)\n",
		spaceID,
		inPath,
		blocksImported,
		opsInState,
		manifest.GetOpCount(),
		manifest.GetHeadConfigSeqno(),
		hex.EncodeToString(manifest.GetHeadConfigHash()),
	)
	if err != nil {
		return err
	}

	// Refuse to report a partial import as done.
	if opsInState < manifest.GetOpCount() {
		return errors.Errorf(
			"imported %d of %d operations: the pending byte caps took a prefix; "+
				"keep the source and import a new pack after this Space checkpoints",
			opsInState,
			manifest.GetOpCount(),
		)
	}
	return nil
}

// printPackStatusSummary writes the standard pack status summary and frontier line.
func printPackStatusSummary(
	w io.Writer,
	spaceID string,
	seqno uint64,
	headHash []byte,
	opCount uint64,
	blockCount uint64,
	frontier string,
) error {
	// Write the one-line head summary followed by the optional blocks:<keys> frontier.
	if _, err := fmt.Fprintf(
		w,
		"Space %s (seqno=%d head=%s ops=%d blocks=%d)\n",
		spaceID,
		seqno,
		hex.EncodeToString(headHash),
		opCount,
		blockCount,
	); err != nil {
		return err
	}
	if frontier != "" {
		_, err := fmt.Fprintf(w, "%s\n", frontier)
		return err
	}
	return nil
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
