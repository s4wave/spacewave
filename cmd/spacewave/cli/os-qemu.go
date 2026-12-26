//go:build !js

package spacewave_cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	forge_task "github.com/s4wave/spacewave/forge/task"
	os_qemu "github.com/s4wave/spacewave/os/qemu"
)

// defaultQemuExportFiles is the default verified boot set exported for QEMU.
var defaultQemuExportFiles = []string{
	"bzImage",
	"rootfs.cpio.lz4",
	"manifest.json",
	"skiff-release",
	"SHA256SUMS",
}

// newOSQemuCommand builds the spacewave os qemu lifecycle and console command group.
func newOSQemuCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	return &cli.Command{
		Name:  "qemu",
		Usage: "export verified build outputs, launch disposable QEMU guests, and attach serial console",
		Subcommands: []*cli.Command{
			newOSQemuExportCommand(common, flags),
			newOSQemuStartCommand(common),
			newOSQemuConsoleCommand(common),
			newOSQemuStatusCommand(common),
			newOSQemuStopCommand(common),
		},
	}
}

// newOSQemuExportCommand exports verified boot artifacts directly from a build
// run's child Space UnixFS output tree with SHA-256 verification.
func newOSQemuExportCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	var (
		childSpaceID string
		outDir       string
		stepName     string
		artifactName string
	)
	return &cli.Command{
		Name:      "export",
		Usage:     "export verified boot artifacts from a completed build run's child Space",
		ArgsUsage: "<run-id> [file ...]",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "child-space",
				Usage:       "child Space ID holding the verified build outputs (optional when --device is set)",
				Destination: &childSpaceID,
			},
			&cli.StringFlag{
				Name:        "out",
				Usage:       "destination directory for exported artifacts",
				Required:    true,
				Destination: &outDir,
			},
			&cli.StringFlag{
				Name:        "step",
				Usage:       "Forge task name holding the output tree",
				Value:       "assemble",
				Destination: &stepName,
			},
			&cli.StringFlag{
				Name:        "artifact",
				Usage:       "output tree name on the Forge task",
				Value:       "images",
				Destination: &artifactName,
			},
		),
		Action: func(c *cli.Context) error {
			// Validate the run ID and apply default boot-set file names when omitted.
			runID := strings.TrimSpace(c.Args().Get(0))
			if runID == "" {
				return errors.New("run ID is required (usage: spacewave os qemu export --child-space <id> --out <dir> <run-id>)")
			}
			files := c.Args().Tail()
			if len(files) == 0 {
				files = defaultQemuExportFiles
			}
			return runOSQemuExport(c, common, runID, childSpaceID, stepName, artifactName, outDir, files)
		},
	}
}

// newOSQemuStartCommand launches a disposable QEMU guest with serial console and QMP sockets.
func newOSQemuStartCommand(common *osCommonArgs) *cli.Command {
	var (
		cfg      os_qemu.SessionConfig
		bootMode string
		detach   bool
	)
	return &cli.Command{
		Name:  "start",
		Usage: "launch a disposable QEMU guest with serial console and QMP sockets",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "runtime-dir", Usage: "directory for console.sock, qmp.sock, serial.log, and qemu.pid", Required: true, Destination: &cfg.RuntimeDir},
			&cli.StringFlag{Name: "qemu", Usage: "QEMU executable path override", Destination: &cfg.QemuPath},
			&cli.StringFlag{Name: "kernel", Usage: "verified bzImage kernel path", Required: true, Destination: &cfg.KernelPath},
			&cli.StringFlag{Name: "initramfs", Usage: "verified initramfs archive path", Destination: &cfg.InitramfsPath},
			&cli.StringFlag{Name: "disk", Usage: "disposable raw virtual disk path (never /dev/*)", Destination: &cfg.DiskPath},
			&cli.Uint64Flag{Name: "disk-size-mb", Usage: "size in MiB when creating a missing disposable disk", Value: 4096, Destination: &cfg.DiskSizeMiB},
			&cli.StringFlag{Name: "config-disk", Usage: "optional secondary config disk image path", Destination: &cfg.ConfigDiskPath},
			&cli.StringFlag{Name: "accel", Usage: "QEMU accelerator (auto, kvm, or tcg)", Value: "auto", Destination: &cfg.Accel},
			&cli.Uint64Flag{Name: "memory-mb", Usage: "guest memory in MiB", Value: 1536, Destination: &cfg.MemoryMiB},
			&cli.Uint64Flag{Name: "vcpus", Usage: "guest vCPU count", Value: 2, Destination: &cfg.VCPUs},
			&cli.StringFlag{Name: "boot-mode", Usage: "guest boot mode (skiffos or spacewave)", Value: "skiffos", Destination: &bootMode},
			&cli.BoolFlag{Name: "user-net", Usage: "attach QEMU user-mode SLIRP NIC and ip=dhcp", Destination: &cfg.EnableUserNet},
			&cli.StringFlag{Name: "extra-kernel-args", Usage: "extra kernel command line arguments", Destination: &cfg.ExtraKernelArgs},
			&cli.BoolFlag{Name: "detach", Usage: "return after launching QEMU instead of waiting for exit", Destination: &detach},
			&cli.StringFlag{Name: "output", Aliases: []string{"o"}, Usage: "output format (text/json/yaml)", Value: "text", Destination: &common.output},
		},
		Action: func(c *cli.Context) error {
			// Validate output format and prepare the session launch context.
			outFmt, err := validateOSOutputFormat(common.output)
			if err != nil {
				return err
			}
			cfg.BootMode = os_qemu.BootMode(strings.ToLower(strings.TrimSpace(bootMode)))
			cfg.Detach = detach
			ctx := context.Background()
			if !detach {
				var stop context.CancelFunc
				ctx, stop = signal.NotifyContext(c.Context, syscall.SIGTERM, syscall.SIGINT)
				defer stop()
			}

			// Start QEMU and report its control socket and serial log paths.
			sess, err := os_qemu.StartSession(ctx, &cfg)
			if err != nil {
				return err
			}
			info := sess.Info()
			if err := renderOSQemuSessionStart(outFmt, info); err != nil {
				return err
			}
			if detach {
				return nil
			}
			defer func() { _ = sess.Stop(context.Background()) }()
			return sess.Wait(ctx)
		},
	}
}

// renderOSQemuSessionStart prints started QEMU session metadata in text, json, or yaml.
func renderOSQemuSessionStart(outFmt string, info os_qemu.SessionInfo) error {
	if outFmt == "json" || outFmt == "yaml" {
		return writeStructuredOSValue(os.Stdout, outFmt, info)
	}
	_, err := fmt.Fprintf(
		os.Stdout,
		"QEMU started\n  PID:            %d\n  Accel:          %s\n  RuntimeDir:     %s\n  ConsoleSocket:  %s\n  QMPSocket:      %s\n  SerialLog:      %s\n",
		info.PID, info.Accel, info.RuntimeDir, info.ConsoleSocket, info.QMPSocket, info.SerialLog,
	)
	return err
}

// newOSQemuConsoleCommand attaches stdin/stdout to a running guest's serial
// console socket or prints the tail of serial.log.
func newOSQemuConsoleCommand(_ *osCommonArgs) *cli.Command {
	var (
		runtimeDir string
		tailBytes  int64
	)
	return &cli.Command{
		Name:  "console",
		Usage: "attach to a running QEMU guest serial console or inspect serial.log",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "runtime-dir", Usage: "QEMU session runtime directory", Required: true, Destination: &runtimeDir},
			&cli.Int64Flag{Name: "tail", Usage: "print the last N bytes of serial.log instead of attaching interactively", Destination: &tailBytes},
		},
		Action: func(c *cli.Context) error {
			// Resolve session paths and either tail serial.log or attach live I/O.
			info, err := os_qemu.InspectSessionDir(runtimeDir)
			if err != nil {
				return err
			}
			if tailBytes > 0 {
				return printSerialLogTail(info.SerialLog, tailBytes)
			}
			ctx, stop := signal.NotifyContext(c.Context, syscall.SIGTERM, syscall.SIGINT)
			defer stop()
			return os_qemu.AttachSerialSocket(ctx, info.ConsoleSocket, os.Stdin, os.Stdout)
		},
	}
}

// newOSQemuStatusCommand inspects a QEMU session directory.
func newOSQemuStatusCommand(common *osCommonArgs) *cli.Command {
	var runtimeDir string
	return &cli.Command{
		Name:  "status",
		Usage: "inspect a QEMU session's liveness, sockets, and serial log size",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "runtime-dir", Usage: "QEMU session runtime directory", Required: true, Destination: &runtimeDir},
			&cli.StringFlag{Name: "output", Aliases: []string{"o"}, Usage: "output format (text/json/yaml)", Value: "text", Destination: &common.output},
		},
		Action: func(c *cli.Context) error {
			// Inspect the session directory and render status in the requested format.
			outFmt, err := validateOSOutputFormat(common.output)
			if err != nil {
				return err
			}
			info, err := os_qemu.InspectSessionDir(runtimeDir)
			if err != nil {
				return err
			}
			if outFmt == "json" || outFmt == "yaml" {
				return writeStructuredOSValue(os.Stdout, outFmt, info)
			}
			_, err = fmt.Fprintf(
				os.Stdout,
				"RuntimeDir:     %s\nRunning:        %v\nPID:            %d\nConsoleSocket:  %s\nQMPSocket:      %s\nSerialLog:      %s (%d bytes)\n",
				info.RuntimeDir, info.Running, info.PID, info.ConsoleSocket, info.QMPSocket, info.SerialLog, info.SerialLogBytes,
			)
			return err
		},
	}
}

// newOSQemuStopCommand cleanly stops a running QEMU session via QMP/SIGTERM.
func newOSQemuStopCommand(_ *osCommonArgs) *cli.Command {
	var runtimeDir string
	return &cli.Command{
		Name:  "stop",
		Usage: "stop a running QEMU session cleanly via QMP and signal escalation",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "runtime-dir", Usage: "QEMU session runtime directory", Required: true, Destination: &runtimeDir},
		},
		Action: func(c *cli.Context) error {
			if err := os_qemu.StopSessionDir(c.Context, runtimeDir); err != nil {
				return err
			}
			_, err := fmt.Fprintf(os.Stdout, "Stopped QEMU session in %s\n", runtimeDir)
			return err
		},
	}
}

// runOSQemuExport streams verified files from a build run's child Space UnixFS
// output tree into outDir and checks every file against SHA256SUMS when present.
func runOSQemuExport(
	c *cli.Context,
	common *osCommonArgs,
	runID, childSpaceID, stepName, artifactName, outDir string,
	files []string,
) error {
	// Route through the remote OS Host Device when --device is provided, matching os flash.
	if strings.TrimSpace(common.deviceQuery) != "" {
		return runOSQemuExportViaDevice(c, common, runID, childSpaceID, stepName, artifactName, outDir, files)
	}
	if strings.TrimSpace(childSpaceID) == "" {
		return errors.New("--child-space is required for local export (or pass --device to export from a remote OS Host)")
	}

	// Mount the child Space World read-only via the local Spacewave daemon.
	ctx := c.Context
	engine, release, _, err := mountSpaceWorldEngine(ctx, c, common.statePath, common.sessionIdx, childSpaceID)
	if err != nil {
		return errors.Wrap(err, "mount build child Space")
	}
	defer release()

	// Locate the Forge task output BlockRef in one read transaction.
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	rootRef, err := resolveForgeTaskOutputRef(ctx, tx, runID, stepName, artifactName)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return errors.Wrap(err, "create export directory")
	}

	// Open the UnixFS output tree, load SHA256SUMS if present, and stream files.
	expectedSums := map[string]string{}
	err = tx.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open the root UnixFS directory at rootRef.
		_, bcs := cs.BuildTransactionAtRef(nil, rootRef)
		tree, terr := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if terr != nil {
			return errors.Wrap(terr, "open build output unixfs tree")
		}

		// Parse SHA256SUMS from the output tree before exporting individual files.
		if sumsData, serr := readUnixFSFileBytes(ctx, tree, "SHA256SUMS"); serr == nil {
			parseSHA256Sums(sumsData, expectedSums)
		}

		// Stream each requested file to disk and verify its SHA-256 digest.
		for _, name := range files {
			clean := strings.TrimPrefix(strings.TrimSpace(name), "./")
			if clean == "" {
				continue
			}
			dstPath := filepath.Join(outDir, clean)
			size, shaHex, werr := exportUnixFSFile(ctx, tree, clean, dstPath)
			if werr != nil {
				return errors.Wrapf(werr, "export %s", clean)
			}
			if want, ok := expectedSums[clean]; ok && !strings.EqualFold(want, shaHex) {
				_ = os.Remove(dstPath)
				return errors.Errorf("SHA-256 mismatch for %s: got %s, want %s", clean, shaHex, want)
			}
			_, _ = fmt.Fprintf(os.Stdout, "exported %s (%d bytes, sha256=%s)\n", clean, size, shaHex)
		}
		return nil
	})
	return err
}

// runOSQemuExportViaDevice exports verified build artifacts from a remote OS
// Host Device via WatchBuildRun, InspectArtifactTree, and ReadRunFile.
func runOSQemuExportViaDevice(
	c *cli.Context,
	common *osCommonArgs,
	runID, childSpaceID, stepName, artifactName, outDir string,
	files []string,
) error {
	// Connect to the selected OS Host Device and load verified artifact entries.
	ctx := c.Context
	host, err := connectOSHost(c, common)
	if err != nil {
		return err
	}
	defer host.release()
	return exportRunArtifactsFromHost(ctx, host, runID, childSpaceID, stepName, artifactName, outDir, files, os.Stdout)
}

// exportRunArtifactsFromHost inspects a verified remote artifact tree and
// streams each requested file into outDir through rooted atomic writes.
func exportRunArtifactsFromHost(
	ctx context.Context,
	host *osHostConnection,
	runID, childSpaceID, stepName, artifactName, outDir string,
	files []string,
	out io.Writer,
) error {
	// Load verified artifact metadata for the requested run, step, and tree.
	snap, items, err := loadVerifiedRunArtifacts(ctx, host, runID, childSpaceID, stepName, artifactName)
	if err != nil {
		return err
	}

	// Stream each requested verified file to outDir with SHA-256 and size verification.
	openReader := func(item osFlashArtifactSummary) io.Reader {
		return &runFileChunkReader{
			ctx:          ctx,
			host:         host,
			runID:        snap.GetRunId(),
			childSpaceID: snap.GetChildSpaceId(),
			stepName:     stepName,
			artifactTree: artifactName,
			filePath:     item.Path,
			totalSize:    item.SizeBytes,
		}
	}
	return exportVerifiedRunFiles(outDir, files, items, openReader, out)
}

// sanitizeExportRelPath validates that raw is a clean relative artifact path
// that cannot traverse above outDir.
func sanitizeExportRelPath(raw string) (string, error) {
	// Reject empty, absolute, backslash, or parent-traversing paths.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsRune(trimmed, '\\') || strings.HasPrefix(trimmed, "/") || filepath.IsAbs(trimmed) || filepath.VolumeName(trimmed) != "" {
		return "", errors.Errorf("invalid export artifact path %q", raw)
	}
	for seg := range strings.SplitSeq(trimmed, "/") {
		if seg == ".." {
			return "", errors.Errorf("export artifact path %q traverses outside destination", raw)
		}
	}
	clean := path.Clean(trimmed)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", errors.Errorf("invalid export artifact path %q", raw)
	}
	return clean, nil
}

// validateExpectedSHA256 verifies that digest is a non-empty 64-char hex SHA-256.
func validateExpectedSHA256(digest string) (string, error) {
	clean := strings.TrimSpace(digest)
	if len(clean) != sha256.Size*2 {
		return "", errors.Errorf("missing or invalid expected SHA-256 digest %q", digest)
	}
	if _, err := hex.DecodeString(clean); err != nil {
		return "", errors.Wrapf(err, "invalid expected SHA-256 digest %q", digest)
	}
	return clean, nil
}

// exportVerifiedRunFiles writes each requested verified artifact from items into
// outDir using openReader, checking every file's SHA-256 digest and exact byte
// count in a staged sibling temp file before atomically renaming into place.
func exportVerifiedRunFiles(
	outDir string,
	files []string,
	items []osFlashArtifactSummary,
	openReader func(item osFlashArtifactSummary) io.Reader,
	out io.Writer,
) error {
	// Open outDir as an os.Root so destination paths and symlinks cannot escape it.
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return errors.Wrap(err, "create export directory")
	}
	root, err := os.OpenRoot(outDir)
	if err != nil {
		return errors.Wrap(err, "open export directory root")
	}
	defer func() { _ = root.Close() }()

	// Stream each requested file into a temporary sibling file, verify it, and rename.
	for _, name := range files {
		clean, perr := sanitizeExportRelPath(name)
		if perr != nil {
			return perr
		}
		if clean == "" {
			continue
		}
		item, ok := findFlashArtifact(items, clean)
		if !ok {
			return errors.Errorf("artifact %q not found in verified outputs", clean)
		}
		wantSHA, derr := validateExpectedSHA256(item.SHA256)
		if derr != nil {
			return errors.Wrapf(derr, "export %s", clean)
		}
		size, shaHex, err := writeVerifiedExportFile(root, openReader(item), clean, item.SizeBytes, wantSHA)
		if err != nil {
			return errors.Wrapf(err, "export %s", clean)
		}
		_, _ = fmt.Fprintf(out, "exported %s (%d bytes, sha256=%s)\n", clean, size, shaHex)
	}
	return nil
}

// writeVerifiedExportFile streams src into a temporary sibling inside root,
// checks exact byte count and SHA-256, and atomically renames it to dstRel.
// Any existing file at dstRel is preserved on failure.
func writeVerifiedExportFile(
	root *os.Root,
	src io.Reader,
	dstRel string,
	expectedSize int64,
	expectedSHA256 string,
) (int64, string, error) {
	// Ensure parent subdirectories exist within root without escaping it.
	parentRel := path.Dir(dstRel)
	if parentRel != "." && parentRel != "" {
		if err := root.MkdirAll(parentRel, 0o755); err != nil {
			return 0, "", errors.Wrapf(err, "create parent dir for %s", dstRel)
		}
	}

	// Refuse writing through an existing destination symlink inside root.
	if info, serr := root.Lstat(dstRel); serr == nil && info.Mode()&os.ModeSymlink != 0 {
		return 0, "", errors.Errorf("destination %q is a symlink", dstRel)
	}

	// Stage the stream into a unique sibling temporary file inside root.
	var randBuf [8]byte
	_, _ = rand.Read(randBuf[:])
	tmpName := "." + path.Base(dstRel) + "." + hex.EncodeToString(randBuf[:]) + ".tmp"
	tmpRel := tmpName
	if parentRel != "." && parentRel != "" {
		tmpRel = path.Join(parentRel, tmpName)
	}
	f, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, "", err
	}

	// Stream payload into the temporary file while computing its SHA-256 digest.
	cleanup := func() { _ = root.Remove(tmpRel) }
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), src)
	closeErr := f.Close()
	if copyErr != nil {
		cleanup()
		return 0, "", copyErr
	}
	if closeErr != nil {
		cleanup()
		return 0, "", closeErr
	}

	// Verify exact byte count and SHA-256 before moving the staged file into place.
	shaHex := hex.EncodeToString(h.Sum(nil))
	if expectedSize >= 0 && n != expectedSize {
		cleanup()
		return 0, "", errors.Errorf("size mismatch for %s: got %d bytes, want %d", dstRel, n, expectedSize)
	}
	if !strings.EqualFold(expectedSHA256, shaHex) {
		cleanup()
		return 0, "", errors.Errorf("SHA-256 mismatch for %s: got %s, want %s", dstRel, shaHex, expectedSHA256)
	}
	if err := root.Rename(tmpRel, dstRel); err != nil {
		cleanup()
		return 0, "", err
	}
	return n, shaHex, nil
}

// resolveForgeTaskOutputRef finds the output BlockRef for (runID, stepName, artifactName).
func resolveForgeTaskOutputRef(
	ctx context.Context,
	ws world.WorldState,
	runID, stepName, artifactName string,
) (*block.BlockRef, error) {
	// Probe both graph and whole Forge job prefixes for the requested task.
	prefixes := []string{
		"forge/job/os-graph-" + runID + "/task/" + stepName,
		"forge/job/os-whole-" + runID + "/task/" + stepName,
	}
	for _, key := range prefixes {
		task, err := forge_task.LookupTaskBody(ctx, ws, key)
		if err != nil || task == nil {
			continue
		}
		for _, v := range task.GetValueSet().GetOutputs() {
			if v.GetName() != artifactName {
				continue
			}
			if bktRef, berr := v.ToBucketRef(); berr == nil && bktRef != nil && !bktRef.GetRootRef().GetEmpty() {
				return bktRef.GetRootRef(), nil
			}
		}
	}
	return nil, errors.Errorf("output %q on task %q not found for run %q", artifactName, stepName, runID)
}

// readUnixFSFileBytes reads a small file from tree into memory.
func readUnixFSFileBytes(ctx context.Context, tree *unixfs_block.FSTree, name string) ([]byte, error) {
	// Resolve name as a regular file and open its streaming handle.
	child, ent, err := tree.LookupFollowDirent(name)
	if err != nil || child == nil || ent == nil || ent.GetNodeType() != unixfs_block.NodeType_NodeType_FILE {
		return nil, errors.Errorf("file %q not found", name)
	}
	fh, err := child.BuildFileHandle(ctx)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(fh)
}

// exportUnixFSFile streams a single file from tree to dstPath and returns its size and SHA-256.
func exportUnixFSFile(ctx context.Context, tree *unixfs_block.FSTree, name, dstPath string) (int64, string, error) {
	// Resolve the UnixFS file handle and create the destination parent directory.
	child, ent, err := tree.LookupFollowDirent(name)
	if err != nil || child == nil || ent == nil || ent.GetNodeType() != unixfs_block.NodeType_NodeType_FILE {
		return 0, "", errors.Errorf("file %q not found in output tree", name)
	}
	fh, err := child.BuildFileHandle(ctx)
	if err != nil {
		return 0, "", err
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return 0, "", err
	}

	// Stream bytes through a temporary file while computing SHA-256.
	tmpPath := dstPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), fh)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return 0, "", copyErr
		}
		return 0, "", closeErr
	}

	// Atomically move the verified file into place.
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// parseSHA256Sums populates dst with filename -> hex digest entries from SHA256SUMS.
func parseSHA256Sums(raw []byte, dst map[string]string) {
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(fields[1], "*"), "./")
		dst[name] = strings.ToLower(fields[0])
	}
}

// printSerialLogTail writes the last tailBytes of logPath to stdout.
func printSerialLogTail(logPath string, tailBytes int64) error {
	// Open serial.log and seek to tailBytes before EOF when the log is larger.
	f, err := os.Open(logPath)
	if err != nil {
		return errors.Wrap(err, "open serial.log")
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() > tailBytes {
		if _, err := f.Seek(st.Size()-tailBytes, io.SeekStart); err != nil {
			return err
		}
	}
	_, err = io.Copy(os.Stdout, f)
	return err
}
