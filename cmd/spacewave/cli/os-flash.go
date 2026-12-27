//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_flash "github.com/s4wave/spacewave/os/flash"
)

// osFlashArtifactKind classifies one verified build output entry so the CLI
// distinguishes flashable disk images from kernels, rootfs archives, and metadata.
type osFlashArtifactKind string

const (
	// osFlashKindDiskImage identifies directly flashable raw/disk image files.
	osFlashKindDiskImage osFlashArtifactKind = "flashable-disk-image"
	// osFlashKindKernel identifies standalone kernel boot payloads.
	osFlashKindKernel osFlashArtifactKind = "kernel"
	// osFlashKindRootfsArchive identifies rootfs archives (cpio, squashfs, tar).
	osFlashKindRootfsArchive osFlashArtifactKind = "rootfs-archive"
	// osFlashKindMetadata identifies manifests, checksums, and logs.
	osFlashKindMetadata osFlashArtifactKind = "metadata"
)

// osFlashArtifactSummary describes one verified artifact from a build run.
type osFlashArtifactSummary struct {
	// Path is the relative file path inside the verified artifact tree.
	Path string `json:"path"`
	// SizeBytes is the verified regular file length in bytes.
	SizeBytes int64 `json:"sizeBytes"`
	// SHA256 is the verified lowercase hex SHA-256 digest from the child-Space manifest.
	SHA256 string `json:"sha256"`
	// Kind classifies disk images, kernels, rootfs archives, and metadata.
	Kind osFlashArtifactKind `json:"kind"`
	// Flashable is true only for directly flashable disk image payloads.
	Flashable bool `json:"flashable"`
}

// inspectArtifactTree invokes OSBuildService.InspectArtifactTree on h.
func (h *osHostConnection) inspectArtifactTree(
	ctx context.Context,
	req *os_build_service.InspectArtifactTreeRequest,
) (*os_build_service.InspectArtifactTreeResponse, error) {
	return h.build.InspectArtifactTree(ctx, req)
}

// fetchRunSnapshot returns the initial BuildRunSnapshot from WatchBuildRun on h.
func (h *osHostConnection) fetchRunSnapshot(
	ctx context.Context,
	req *os_build_service.WatchBuildRunRequest,
) (*os_build_service.BuildRunSnapshot, error) {
	return fetchSingleRunSnapshot(ctx, h.build, req)
}

// newOSFlashCommand builds the spacewave os flash subcommand group for verified
// artifact inspection, safe target validation, dry-run preview, and verified
// writing to disposable image files or simulated removable targets.
func newOSFlashCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	return &cli.Command{
		Name:  "flash",
		Usage: "inspect verified OS images and safely preview or write to disposable image files",
		Subcommands: []*cli.Command{
			newOSFlashInspectCommand(common, slices.Clone(flags)),
			newOSFlashTargetsCommand(common, slices.Clone(flags)),
			newOSFlashWriteCommand(common, slices.Clone(flags)),
		},
	}
}

// newOSFlashInspectCommand builds spacewave os flash inspect.
func newOSFlashInspectCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	var (
		childSpaceID string
		artifactTree string
	)
	return &cli.Command{
		Name:      "inspect",
		Aliases:   []string{"preview"},
		Usage:     "inspect verified build outputs and classify flashable images vs kernels/archives",
		ArgsUsage: "<run-id>",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "child-space",
				Usage:       "disposable child Space ID for post-restart reconnect",
				Destination: &childSpaceID,
			},
			&cli.StringFlag{
				Name:        "artifact",
				Usage:       "output tree name to inspect (defaults to primary images tree)",
				Destination: &artifactTree,
			},
		),
		Action: func(c *cli.Context) error {
			return runOSFlashInspect(c, common, strings.TrimSpace(c.Args().First()), childSpaceID, artifactTree)
		},
	}
}

// newOSFlashTargetsCommand builds spacewave os flash targets.
func newOSFlashTargetsCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	var targetFile string
	var capacityBytes int64
	return &cli.Command{
		Name:  "targets",
		Usage: "validate a disposable image file target and report safety refusals",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "target-file",
				Usage:       "disposable local image file path to validate for rehearsal",
				Destination: &targetFile,
			},
			&cli.Int64Flag{
				Name:        "capacity-bytes",
				Usage:       "simulated removable media capacity in bytes (default 4 GiB)",
				Value:       4 << 30,
				Destination: &capacityBytes,
			},
		),
		Action: func(c *cli.Context) error {
			return runOSFlashTargets(common, targetFile, capacityBytes)
		},
	}
}

// newOSFlashWriteCommand builds spacewave os flash write.
func newOSFlashWriteCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	var (
		childSpaceID     string
		artifactTree     string
		targetFile       string
		capacityBytes    int64
		dryRun           bool
		confirmOverwrite bool
		allowNonDisk     bool
	)
	return &cli.Command{
		Name:      "write",
		Usage:     "dry-run or write a verified child-Space artifact to a disposable image file with SHA-256 readback",
		ArgsUsage: "<run-id> <artifact-path>",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "child-space",
				Usage:       "disposable child Space ID for post-restart reconnect",
				Destination: &childSpaceID,
			},
			&cli.StringFlag{
				Name:        "artifact",
				Usage:       "output tree name (defaults to primary images tree)",
				Destination: &artifactTree,
			},
			&cli.StringFlag{
				Name:        "target-file",
				Usage:       "disposable local file path to write (physical /dev/* block devices are refused)",
				Required:    true,
				Destination: &targetFile,
			},
			&cli.Int64Flag{
				Name:        "capacity-bytes",
				Usage:       "simulated removable target capacity in bytes (default 4 GiB)",
				Value:       4 << 30,
				Destination: &capacityBytes,
			},
			&cli.BoolFlag{
				Name:        "dry-run",
				Usage:       "preview verified artifact, digest, and target capacity without writing bytes",
				Value:       true,
				Destination: &dryRun,
			},
			&cli.BoolFlag{
				Name:        "confirm-overwrite",
				Usage:       "explicitly confirm overwriting --target-file when --dry-run=false",
				Destination: &confirmOverwrite,
			},
			&cli.BoolFlag{
				Name:        "allow-non-disk",
				Usage:       "allow exporting a verified kernel or rootfs archive to --target-file",
				Destination: &allowNonDisk,
			},
		),
		Action: func(c *cli.Context) error {
			runID := strings.TrimSpace(c.Args().Get(0))
			artPath := strings.TrimSpace(c.Args().Get(1))
			return runOSFlashWrite(c, common, runID, childSpaceID, artifactTree, artPath, targetFile, capacityBytes, dryRun, confirmOverwrite, allowNonDisk)
		},
	}
}

// runOSFlashInspect inspects a verified build run and classifies its artifacts.
func runOSFlashInspect(c *cli.Context, common *osCommonArgs, runID, childSpaceID, artifactTree string) error {
	// Validate arguments and connect to the remote OS Host.
	if runID == "" {
		return errors.New("run ID is required (usage: spacewave os flash inspect <run-id>)")
	}
	outFmt, err := validateOSOutputFormat(common.output)
	if err != nil {
		return err
	}
	host, err := connectOSHost(c, common)
	if err != nil {
		return err
	}
	defer host.release()

	// Inspect the build run and its verified artifact tree manifest.
	snap, items, err := loadVerifiedFlashArtifacts(c.Context, host, runID, childSpaceID, artifactTree)
	if err != nil {
		return err
	}
	if outFmt == "json" || outFmt == "yaml" {
		return writeStructuredOSValue(os.Stdout, outFmt, map[string]any{
			"runId":           snap.GetRunId(),
			"phase":           snap.GetPhase().String(),
			"outputsVerified": snap.GetOutputsVerified(),
			"childSpaceId":    snap.GetChildSpaceId(),
			"artifacts":       items,
		})
	}
	return renderOSFlashInspectText(os.Stdout, snap, items)
}

// runOSFlashTargets validates a disposable target file and prints safety rules.
func runOSFlashTargets(common *osCommonArgs, targetFile string, capacityBytes int64) error {
	// Validate output format and handle the default safety summary when no target is given.
	outFmt, err := validateOSOutputFormat(common.output)
	if err != nil {
		return err
	}
	target := strings.TrimSpace(targetFile)
	if target == "" {
		return writeFlashTargetsDefault(os.Stdout, outFmt)
	}

	// Validate the requested disposable file target and report capacity and safety posture.
	dev, err := validateSafeFlashTargetFile(target, capacityBytes)
	if err != nil {
		return err
	}
	if outFmt == "json" || outFmt == "yaml" {
		return writeStructuredOSValue(os.Stdout, outFmt, map[string]any{
			"path":                 dev.Path,
			"label":                dev.Label,
			"capacityBytes":        dev.SizeBytes,
			"simulatedRemovable":   dev.Removable,
			"physicalFlashAllowed": false,
			"status":               "SAFE_DISPOSABLE_TARGET",
		})
	}
	_, err = fmt.Fprintf(
		os.Stdout,
		"Target:   %s (%s)\nCapacity: %d bytes\nMode:     SAFE_DISPOSABLE_TARGET (physical /dev/* devices refused)\n",
		dev.Path, dev.Label, dev.SizeBytes,
	)
	return err
}

// writeFlashTargetsDefault prints the physical-flash safety notice when no --target-file is passed.
func writeFlashTargetsDefault(w io.Writer, outFmt string) error {
	const msg = "Physical block-device flashing is disabled in CLI rehearsal. Pass --target-file <path> to validate a disposable image file."
	if outFmt == "json" || outFmt == "yaml" {
		return writeStructuredOSValue(w, outFmt, map[string]any{
			"physicalFlashAllowed": false,
			"message":              msg,
		})
	}
	_, err := fmt.Fprintln(w, msg)
	return err
}

// runOSFlashWrite previews or writes one verified child-Space artifact to a disposable file.
func runOSFlashWrite(
	c *cli.Context,
	common *osCommonArgs,
	runID, childSpaceID, artifactTree, artPath, targetFile string,
	capacityBytes int64,
	dryRun, confirmOverwrite, allowNonDisk bool,
) error {
	// Validate arguments and enforce physical-device refusal upfront.
	if runID == "" || artPath == "" {
		return errors.New("usage: spacewave os flash write --target-file <path> <run-id> <artifact-path>")
	}
	outFmt, err := validateOSOutputFormat(common.output)
	if err != nil {
		return err
	}
	dev, err := validateSafeFlashTargetFile(targetFile, capacityBytes)
	if err != nil {
		return err
	}
	if !dryRun && !confirmOverwrite {
		return errors.New("refusing write without explicit --confirm-overwrite (or keep --dry-run=true for safe preview)")
	}

	// Connect to the remote OS Host and verify the run and selected artifact.
	host, err := connectOSHost(c, common)
	if err != nil {
		return err
	}
	defer host.release()
	snap, items, err := loadVerifiedFlashArtifacts(c.Context, host, runID, childSpaceID, artifactTree)
	if err != nil {
		return err
	}
	if snap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !snap.GetOutputsVerified() {
		return errors.Errorf("refusing flash from unverified or non-succeeded run %s (phase=%s verified=%v)",
			snap.GetRunId(), snap.GetPhase().String(), snap.GetOutputsVerified())
	}

	// Locate the exact verified artifact entry and validate type and capacity.
	selected, ok := findFlashArtifact(items, artPath)
	if !ok {
		return errors.Errorf("artifact %q not found in verified outputs for run %s", artPath, snap.GetRunId())
	}
	if !selected.Flashable && !allowNonDisk {
		return errors.Errorf("refusing to flash non-disk artifact %q (kind=%s); pass --allow-non-disk to export it to a disposable file",
			selected.Path, selected.Kind)
	}
	if selected.SizeBytes > dev.SizeBytes {
		return errors.Errorf("artifact %q (%d bytes) exceeds target capacity (%d bytes)",
			selected.Path, selected.SizeBytes, dev.SizeBytes)
	}

	// Return safe preview without writing any bytes when --dry-run is true.
	if dryRun {
		if outFmt == "json" || outFmt == "yaml" {
			return writeStructuredOSValue(os.Stdout, outFmt, map[string]any{
				"mode":          "dry-run",
				"runId":         snap.GetRunId(),
				"artifactPath":  selected.Path,
				"artifactKind":  selected.Kind,
				"sizeBytes":     selected.SizeBytes,
				"sha256":        selected.SHA256,
				"targetFile":    dev.Path,
				"capacityBytes": dev.SizeBytes,
				"physicalFlash": false,
			})
		}
		_, err = fmt.Fprintf(
			os.Stdout,
			"DRY-RUN PREVIEW (no bytes written; never flashes physical media)\n"+
				"  Run:      %s\n  Artifact: %s (%s, %d bytes)\n  SHA-256:  %s\n"+
				"  Target:   %s (capacity %d bytes)\n",
			snap.GetRunId(), selected.Path, selected.Kind, selected.SizeBytes, selected.SHA256, dev.Path, dev.SizeBytes,
		)
		return err
	}

	// Stream verified bytes from the child Space through os_flash.WriteImageToDevice
	// with full SHA-256 readback verification.
	reader := &runFileChunkReader{
		ctx:          c.Context,
		host:         host,
		runID:        snap.GetRunId(),
		childSpaceID: snap.GetChildSpaceId(),
		artifactTree: artifactTree,
		filePath:     selected.Path,
		totalSize:    selected.SizeBytes,
	}
	defer func() { _ = reader.Close() }()
	readbackSHA, err := os_flash.WriteImageToDevice(c.Context, reader, dev, selected.SizeBytes, nil)
	if err != nil {
		return errors.Wrap(err, "write verified image to disposable target file")
	}
	if selected.SHA256 != "" && !strings.EqualFold(readbackSHA, selected.SHA256) {
		return errors.Errorf("readback SHA-256 %s does not match verified manifest SHA-256 %s", readbackSHA, selected.SHA256)
	}
	if outFmt == "json" || outFmt == "yaml" {
		return writeStructuredOSValue(os.Stdout, outFmt, map[string]any{
			"mode":           "disposable-file-write",
			"runId":          snap.GetRunId(),
			"artifactPath":   selected.Path,
			"sizeBytes":      selected.SizeBytes,
			"targetFile":     dev.Path,
			"readbackSha256": readbackSHA,
			"manifestSha256": selected.SHA256,
			"verified":       true,
			"physicalFlash":  false,
		})
	}
	_, err = fmt.Fprintf(
		os.Stdout,
		"Wrote %d bytes to disposable file %s\n  Artifact:        %s\n"+
			"  Readback SHA256: %s\n  Manifest SHA256: %s\n"+
			"  Physical flash:  false (disposable file rehearsal)\n",
		selected.SizeBytes, dev.Path, selected.Path, readbackSHA, selected.SHA256,
	)
	return err
}

// loadVerifiedFlashArtifacts fetches the run snapshot and verified artifact entries.
func loadVerifiedFlashArtifacts(
	ctx context.Context,
	host *osHostConnection,
	runID, childSpaceID, artifactTree string,
) (*os_build_service.BuildRunSnapshot, []osFlashArtifactSummary, error) {
	return loadVerifiedRunArtifacts(ctx, host, runID, childSpaceID, "", artifactTree)
}

// loadVerifiedRunArtifacts fetches the run snapshot and verified artifact entries
// for an optional stepName and artifactTree, rejecting unverified responses.
func loadVerifiedRunArtifacts(
	ctx context.Context,
	host *osHostConnection,
	runID, childSpaceID, stepName, artifactTree string,
) (*os_build_service.BuildRunSnapshot, []osFlashArtifactSummary, error) {
	// Fetch the current build run snapshot via WatchBuildRun.
	snap, err := host.fetchRunSnapshot(ctx, &os_build_service.WatchBuildRunRequest{
		RunId:        runID,
		ChildSpaceId: strings.TrimSpace(childSpaceID),
	})
	if err != nil {
		return nil, nil, errors.Wrap(err, "inspect build run")
	}
	if snap == nil {
		return nil, nil, errors.New("empty build run snapshot")
	}

	// Read individual verified file entries with SHA-256 digests from the child Space.
	treeResp, err := host.inspectArtifactTree(ctx, &os_build_service.InspectArtifactTreeRequest{
		RunId:        snap.GetRunId(),
		ChildSpaceId: snap.GetChildSpaceId(),
		StepName:     strings.TrimSpace(stepName),
		ArtifactName: strings.TrimSpace(artifactTree),
	})
	if err != nil {
		return nil, nil, errors.Wrap(err, "inspect verified artifact tree")
	}
	if !treeResp.GetVerified() {
		return nil, nil, errors.New("artifact tree is not verified")
	}
	entries := treeResp.GetManifest().GetEntries()
	items := make([]osFlashArtifactSummary, 0, len(entries))
	for _, e := range entries {
		if e.GetSymlinkTarget() != "" || (e.GetSize() <= 0 && e.GetSha256() == "") {
			continue
		}
		kind, flashable := classifyOSFlashArtifact(e.GetPath())
		items = append(items, osFlashArtifactSummary{
			Path:      e.GetPath(),
			SizeBytes: max(e.GetSize(), 0),
			SHA256:    e.GetSha256(),
			Kind:      kind,
			Flashable: flashable,
		})
	}
	return snap, items, nil
}

// classifyOSFlashArtifact distinguishes flashable disk images from kernels,
// rootfs archives, and metadata files.
func classifyOSFlashArtifact(relPath string) (osFlashArtifactKind, bool) {
	base := strings.ToLower(path.Base(strings.TrimSpace(relPath)))
	switch {
	case strings.HasSuffix(base, ".img"),
		strings.HasSuffix(base, ".raw"),
		strings.HasSuffix(base, ".iso"),
		strings.HasSuffix(base, ".sdcard"),
		strings.HasSuffix(base, ".wic"):
		return osFlashKindDiskImage, true
	case base == "bzimage" || base == "image" || base == "zimage" || strings.HasPrefix(base, "vmlinuz"):
		return osFlashKindKernel, false
	case strings.Contains(base, ".cpio"),
		strings.HasSuffix(base, ".squashfs"),
		strings.HasSuffix(base, ".tar"),
		strings.HasSuffix(base, ".tar.gz"),
		strings.HasSuffix(base, ".tar.xz"),
		strings.HasSuffix(base, ".tar.zst"):
		return osFlashKindRootfsArchive, false
	default:
		return osFlashKindMetadata, false
	}
}

// validateSafeFlashTargetFile validates a disposable file path and refuses all
// physical /dev/* block devices and malformed paths.
func validateSafeFlashTargetFile(rawPath string, capacityBytes int64) (os_flash.DeviceTarget, error) {
	// Refuse empty, traversal, and physical /dev/* block-device paths.
	cleaned := filepath.Clean(strings.TrimSpace(rawPath))
	if cleaned == "" || cleaned == "." || strings.Contains(cleaned, "..") {
		return os_flash.DeviceTarget{}, errors.New("flash: invalid --target-file path")
	}
	if strings.HasPrefix(cleaned, "/dev/") || cleaned == "/dev" {
		return os_flash.DeviceTarget{}, errors.Errorf("flash: refusing physical block device %q; use a disposable --target-file for safe rehearsal", cleaned)
	}
	if capacityBytes <= 0 {
		return os_flash.DeviceTarget{}, errors.New("flash: --capacity-bytes must be positive")
	}

	// Construct and validate the disposable target descriptor via os_flash.
	dev := os_flash.DeviceTarget{
		Path:      cleaned,
		Label:     "disposable-image-file",
		SizeBytes: capacityBytes,
		Removable: true,
	}
	if err := os_flash.ValidateDeviceTarget(dev); err != nil {
		return os_flash.DeviceTarget{}, err
	}
	return dev, nil
}

// findFlashArtifact looks up artPath in items by exact or cleaned relative path.
func findFlashArtifact(items []osFlashArtifactSummary, artPath string) (osFlashArtifactSummary, bool) {
	clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(artPath)), "/")
	for _, it := range items {
		if strings.TrimPrefix(path.Clean("/"+it.Path), "/") == clean {
			return it, true
		}
	}
	return osFlashArtifactSummary{}, false
}

// renderOSFlashInspectText formats verified flash artifacts as an aligned table.
func renderOSFlashInspectText(w io.Writer, snap *os_build_service.BuildRunSnapshot, items []osFlashArtifactSummary) error {
	// Print run verification summary and classified artifact table.
	_, _ = fmt.Fprintf(w, "Run:              %s\nPhase:            %s\nOutputs verified: %v\nChild Space:      %s\n\n",
		snap.GetRunId(), snap.GetPhase().String(), snap.GetOutputsVerified(), snap.GetChildSpaceId())
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "PATH\tKIND\tFLASHABLE\tBYTES\tSHA256")
	for _, it := range items {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%v\t%d\t%s\n", it.Path, it.Kind, it.Flashable, it.SizeBytes, it.SHA256)
	}
	return tw.Flush()
}

const (
	// flashReadChunkBytes is the per-RPC slice size requested during flash streaming (1 MiB).
	flashReadChunkBytes uint32 = 1 << 20
	// flashReadPrefetchWindow bounds concurrent in-flight ReadRunFile RPCs (4 MiB max).
	flashReadPrefetchWindow = 4
)

// pendingRunChunk holds one in-flight ReadRunFile RPC result in stream order.
type pendingRunChunk struct {
	done      chan struct{}
	offset    int64
	requested uint32
	data      []byte
	err       error
}

// runFileChunkReader streams a child-Space UnixFS file in bounded pipelined
// ReadRunFile chunks while preserving strict byte ordering and memory bounds.
type runFileChunkReader struct {
	ctx            context.Context
	host           *osHostConnection
	fetchFn        func(context.Context, *os_build_service.ReadRunFileRequest) (*os_build_service.ReadRunFileResponse, error)
	runID          string
	childSpaceID   string
	stepName       string
	artifactTree   string
	filePath       string
	totalSize      int64
	chunkSize      uint32
	prefetchWindow int

	offset          int64
	nextFetchOffset int64
	probedChunkSize bool
	buf             []byte
	queue           []*pendingRunChunk
	prefetchCtx     context.Context
	prefetchCancel  context.CancelFunc
	wg              sync.WaitGroup
}

// Read implements io.Reader over bounded, pipelined ReadRunFile RPC slices.
func (r *runFileChunkReader) Read(p []byte) (int, error) {
	// Drain buffered bytes from the current chunk first.
	if len(r.buf) > 0 {
		n := copy(p, r.buf)
		r.buf = r.buf[n:]
		return n, nil
	}
	if r.offset >= r.totalSize {
		return 0, io.EOF
	}

	// Ensure the prefetch pipeline is initialized and pop the head chunk slot.
	r.ensurePrefetch()
	r.fillPrefetch()
	if len(r.queue) == 0 {
		return 0, io.EOF
	}
	slot := r.queue[0]
	r.queue = r.queue[1:]

	// Wait for the head chunk to arrive and fail closed on any RPC error.
	<-slot.done
	if slot.err != nil {
		_ = r.Close()
		return 0, slot.err
	}
	data := slot.data
	if len(data) == 0 {
		_ = r.Close()
		if r.offset < r.totalSize {
			return 0, io.ErrUnexpectedEOF
		}
		return 0, io.EOF
	}

	// Adapt chunkSize on the initial probe and restart speculative prefetch
	// from the actual consumed offset on any short response before EOF so
	// bytes are never skipped.
	r.offset += int64(len(data))
	shortChunk := uint32(len(data)) < slot.requested && r.offset < r.totalSize //nolint:gosec // bounded by slot.requested
	if !r.probedChunkSize {
		r.probedChunkSize = true
		if shortChunk {
			r.chunkSize = uint32(len(data)) //nolint:gosec // bounded by slot.requested
			r.resetPrefetch(r.offset)
		}
	} else if shortChunk {
		r.resetPrefetch(r.offset)
	}
	r.fillPrefetch()

	// Copy the returned chunk into p and buffer any remainder.
	n := copy(p, data)
	r.buf = data[n:]
	return n, nil
}

// Close cancels any in-flight prefetch RPCs and waits for their goroutines to exit.
func (r *runFileChunkReader) Close() error {
	// Cancel the prefetch context and wait for every worker goroutine.
	if r.prefetchCancel != nil {
		r.prefetchCancel()
	}
	r.wg.Wait()
	r.queue = nil
	return nil
}

// ensurePrefetch initializes defaults and the cancellable prefetch context once.
func (r *runFileChunkReader) ensurePrefetch() {
	// Apply default 1 MiB chunk size, 4-chunk window, and host fetch function.
	if r.chunkSize == 0 {
		r.chunkSize = flashReadChunkBytes
	}
	if r.prefetchWindow <= 0 {
		r.prefetchWindow = flashReadPrefetchWindow
	}
	if r.fetchFn == nil && r.host != nil {
		r.fetchFn = r.host.readRunFile
	}
	if r.prefetchCtx == nil {
		baseCtx := r.ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		r.prefetchCtx, r.prefetchCancel = context.WithCancel(baseCtx)
	}
}

// resetPrefetch discards speculative slots after shrinking chunkSize for an older host.
func (r *runFileChunkReader) resetPrefetch(nextOffset int64) {
	// Cancel and join any in-flight speculative RPCs, then start fresh at nextOffset.
	if r.prefetchCancel != nil {
		r.prefetchCancel()
	}
	r.wg.Wait()
	r.queue = nil
	r.nextFetchOffset = nextOffset
	baseCtx := r.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	r.prefetchCtx, r.prefetchCancel = context.WithCancel(baseCtx)
}

// fillPrefetch launches bounded ReadRunFile RPCs up to prefetchWindow slots.
func (r *runFileChunkReader) fillPrefetch() {
	// Before the first chunk confirms server chunk cap, keep only 1 RPC in flight.
	limit := r.prefetchWindow
	if !r.probedChunkSize {
		limit = 1
	}
	for len(r.queue) < limit && r.nextFetchOffset < r.totalSize {
		off := r.nextFetchOffset
		remaining := r.totalSize - off
		reqSize := r.chunkSize
		if int64(reqSize) > remaining {
			reqSize = uint32(remaining) //nolint:gosec // bounded by reqSize
		}
		r.nextFetchOffset += int64(reqSize)
		slot := &pendingRunChunk{
			done:      make(chan struct{}),
			offset:    off,
			requested: reqSize,
		}
		r.queue = append(r.queue, slot)
		ctx := r.prefetchCtx
		fetch := r.fetchFn
		req := &os_build_service.ReadRunFileRequest{
			RunId:        r.runID,
			ChildSpaceId: r.childSpaceID,
			StepName:     strings.TrimSpace(r.stepName),
			ArtifactName: strings.TrimSpace(r.artifactTree),
			Path:         r.filePath,
			Offset:       uint64(max(off, 0)),
			MaxBytes:     reqSize,
		}
		r.wg.Go(func() {
			defer close(slot.done)
			resp, err := fetch(ctx, req)
			if err != nil {
				slot.err = err
				return
			}
			slot.data = resp.GetData()
		})
	}
}
