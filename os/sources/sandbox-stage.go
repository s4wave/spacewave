package os_sources

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/configset"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/klauspost/compress/zstd"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/s4wave/spacewave/db/world"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/util/labels"
)

const (
	// defaultStageMilliCPU allocates 2 virtual CPUs per staging sandbox task.
	defaultStageMilliCPU = 2000
	// defaultStageMemoryBytes allocates 2 GiB memory per staging sandbox task.
	defaultStageMemoryBytes = 2 << 30
	// deterministicTarEpoch fixes timestamps for reproducible UnixFS imports.
	deterministicTarEpoch = 1700000000
)

// forbiddenHostPrefixes lists host OS system and user directories that must
// never be mounted directly or reached through symlinks from a sandbox root or
// staging bind mount.
var forbiddenHostPrefixes = []string{
	"/etc",
	"/usr",
	"/var",
	"/lib",
	"/lib64",
	"/bin",
	"/sbin",
	"/boot",
	"/root",
	"/home",
	"/Users",
	"/proc",
	"/sys",
	"/dev",
	"/run",
	"/opt",
	"/srv",
	"/System",
	"/Library",
	"/Applications",
	"/Volumes",
	"/private/etc",
	"/private/var/db",
	"/private/var/lib",
	"/private/var/root",
}

// SandboxStageRequest configures one isolated Forge Sandbox staging task.
type SandboxStageRequest struct {
	// SpaceID identifies the Space requesting sandbox execution.
	SpaceID string
	// StepName names this staging step in the Forge job graph.
	StepName string
	// ToolRoot selects the non-host root for the staging container. Prefer
	// UnixfsRoot or OciRoot; HostRoot is only permitted for an explicit
	// dedicated trusted toolroot directory validated by TrustedToolRootGuard.
	ToolRoot *forge_sandbox.SandboxRoot
	// IsolationFloor specifies the minimum sandbox boundary (defaults to bwrap).
	IsolationFloor forge_sandbox.IsolationFloor
	// InputRefs maps logical input names to immutable UnixFS BlockRefs mounted
	// read-only under /tmp/in/<name>.
	InputRefs map[string]*block.BlockRef
	// Entrypoint is the sandbox command and arguments executed inside /tmp.
	Entrypoint []string
	// ExtraEnv adds deterministic environment variables to the sandbox.
	ExtraEnv map[string]string
	// OutputTrees names directories under /tmp/out published as UnixFS trees.
	OutputTrees []string
	// OutputFiles names regular diagnostic files under /tmp/out to publish.
	OutputFiles []string
	// MilliCPU overrides defaultStageMilliCPU when positive.
	MilliCPU uint64
	// MemoryBytes overrides defaultStageMemoryBytes when positive.
	MemoryBytes uint64
}

// ValidateSandboxSpec enforces the fail-closed sandbox security contract:
// isolation floor >= bwrap, offline network mode, no host / root, symlink-aware
// resolution on any existing host paths or ancestors, and no host package DB or
// host system/user directory exposure.
func ValidateSandboxSpec(spec *forge_sandbox.SandboxSpec) error {
	return ValidateSandboxSpecWithGuard(spec, nil)
}

// ValidateSandboxSpecWithGuard enforces ValidateSandboxSpec plus, when guard is
// non-nil, dedicated trusted toolroot confinement (existence, trusted base dir,
// marker file, and interior symlink containment) on any HostRoot.
func ValidateSandboxSpecWithGuard(spec *forge_sandbox.SandboxSpec, guard *TrustedToolRootGuard) error {
	// Reject nil specs, weak isolation floors, and non-offline network modes.
	if spec == nil {
		return errors.Wrap(ErrHostRootForbidden, "sandbox spec is nil")
	}
	if spec.GetIsolationFloor() < forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP {
		return errors.Wrapf(ErrHostRootForbidden, "isolation floor %s is below bwrap minimum", spec.GetIsolationFloor().String())
	}
	if spec.GetNetworkMode() != forge_sandbox.NetworkMode_NETWORK_MODE_NONE {
		return errors.Wrapf(ErrHostRootForbidden, "staging sandbox requires NETWORK_MODE_NONE, got %s", spec.GetNetworkMode().String())
	}

	// Refuse empty roots or any HostRoot escaping to host system/user trees.
	root := spec.GetRoot()
	if root == nil || root.GetSource() == nil {
		return errors.Wrap(ErrHostRootForbidden, "sandbox root is required; host / fallback is forbidden")
	}
	if hr := root.GetHost(); hr != nil {
		if guard != nil {
			if _, err := guard.ValidateToolRoot(hr.GetHostPath()); err != nil {
				return err
			}
		} else if _, err := ResolveAndValidateHostPath("sandbox root", hr.GetHostPath(), false); err != nil {
			return err
		}
	}

	// Inspect every mount to forbid host / binds, symlink escapes, or host DBs.
	for _, m := range spec.GetMounts() {
		target := filepath.Clean(strings.TrimSpace(m.GetTarget()))
		if target == "/" || target == "." || !strings.HasPrefix(target, "/") {
			return errors.Wrapf(ErrHostRootForbidden, "sandbox mount target %q cannot target root /", m.GetTarget())
		}
		if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND || m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_UNKNOWN {
			if _, err := ResolveAndValidateHostPath("mount source", m.GetSource(), false); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateDisposableHostPathLexical rejects empty paths, parent traversal, host
// root "/", and host OS system or user directory prefixes lexically before
// symlink resolution.
func validateDisposableHostPathLexical(label, rawPath string) error {
	// Reject relative paths, empty strings, and explicit ".." segments.
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") {
		return errors.Wrapf(ErrHostRootForbidden, "%s %q must be an absolute path outside host /", label, rawPath)
	}
	if slices.Contains(strings.Split(trimmed, "/"), "..") {
		return errors.Wrapf(ErrHostRootForbidden, "%s %q cannot contain parent traversal", label, rawPath)
	}
	return validateResolvedHostPath(label, filepath.Clean(trimmed))
}

// BuildStageTarget constructs a validated, deterministic forge/lib/sandbox
// Target for reproducible offline source staging.
func BuildStageTarget(req *SandboxStageRequest) (*forge_target.Target, error) {
	// Validate required request fields and defaults.
	if req == nil || strings.TrimSpace(req.SpaceID) == "" || len(req.Entrypoint) == 0 {
		return nil, errors.Wrap(ErrInvalidPin, "sandbox stage request requires space ID and entrypoint")
	}
	if stepName := strings.TrimSpace(req.StepName); stepName != "" {
		if err := labels.ValidateDNSLabel(stepName); err != nil {
			return nil, errors.Wrapf(ErrInvalidPin, "sandbox step name %q is not a valid RFC 1123 DNS label: %v", stepName, err)
		}
	}
	floor := req.IsolationFloor
	if floor == forge_sandbox.IsolationFloor_ISOLATION_FLOOR_UNKNOWN {
		floor = forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP
	}
	milliCPU := req.MilliCPU
	if milliCPU == 0 {
		milliCPU = defaultStageMilliCPU
	}
	memBytes := req.MemoryBytes
	if memBytes == 0 {
		memBytes = defaultStageMemoryBytes
	}

	// Build deterministic sandbox environment and read-only input mount map.
	env := map[string]string{
		"PATH":              "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"LC_ALL":            "C",
		"SOURCE_DATE_EPOCH": strconv.Itoa(deterministicTarEpoch),
		"TMPDIR":            "/tmp/work",
	}
	maps.Copy(env, req.ExtraEnv)
	inputMounts := make(map[string]string, len(req.InputRefs))
	var inputs []*forge_target.Input
	for _, name := range slices.Sorted(maps.Keys(req.InputRefs)) {
		ref := req.InputRefs[name]
		if ref == nil || ref.GetEmpty() {
			return nil, errors.Wrapf(ErrInvalidPin, "sandbox input %q has empty block ref", name)
		}
		inputMounts[name] = "/tmp/in/" + name
		inputs = append(inputs, &forge_target.Input{
			Name:      name,
			InputType: forge_target.InputType_InputType_VALUE,
			Value:     forge_value.NewValueWithBlockRef(name, ref.CloneVT()),
		})
	}

	// Assemble SandboxSpec with disposable tmpfs /tmp and fail-closed validation.
	spec := &forge_sandbox.SandboxSpec{
		Root:           req.ToolRoot.CloneVT(),
		IsolationFloor: floor,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
		},
		Entrypoint:  slices.Clone(req.Entrypoint[:1]),
		Args:        slices.Clone(req.Entrypoint[1:]),
		Env:         env,
		Workdir:     "/tmp",
		MilliCpu:    milliCPU,
		MemoryBytes: memBytes,
		Backend: &forge_sandbox.SandboxSpec_Bwrap{
			Bwrap: &forge_sandbox.BwrapBackendConfig{DieWithParent: true},
		},
	}
	if err := ValidateSandboxSpec(spec); err != nil {
		return nil, err
	}

	// Validate forge/lib/sandbox Config and encode with canonical sorted JSON.
	outTrees := slices.Clone(req.OutputTrees)
	if len(outTrees) == 0 {
		outTrees = []string{"staged"}
	}
	cfg := &forge_lib_sandbox.Config{
		Spec:        spec,
		SpaceId:     req.SpaceID,
		OutputDir:   "/tmp/out",
		Outputs:     slices.Clone(req.OutputFiles),
		InputMounts: inputMounts,
		OutputTrees: outTrees,
	}
	if err := cfg.Validate(); err != nil {
		return nil, errors.Wrap(err, "validate sandbox controller config")
	}
	ctrlCfg, err := configset_proto.NewControllerConfig(configset.NewControllerConfig(1, cfg), true)
	if err != nil {
		return nil, errors.Wrap(err, "encode sandbox controller config")
	}

	// Declare every output tree, output file, and exit_code on the Forge Target.
	outNames := make([]string, 0, len(outTrees)+len(req.OutputFiles)+1)
	outNames = append(outNames, outTrees...)
	outNames = append(outNames, req.OutputFiles...)
	if !slices.Contains(outNames, "exit_code") {
		outNames = append(outNames, "exit_code")
	}
	slices.Sort(outNames)
	outputs := make([]*forge_target.Output, 0, len(outNames))
	for _, name := range outNames {
		outputs = append(outputs, &forge_target.Output{
			Name:       name,
			OutputType: forge_target.OutputType_OutputType_EXEC,
			ExecOutput: name,
		})
	}
	return &forge_target.Target{
		Inputs:  inputs,
		Outputs: outputs,
		Exec: &forge_target.Exec{
			Controller:   ctrlCfg,
			ReuseOutputs: true,
		},
	}, nil
}

// ImportTarFromUnixFS streams a staged tar archive stored at srcRelPath inside
// srcRootRef directly into a new UnixFS directory tree committed through engine
// under dstObjKey inside one storage transaction, never buffering the entire
// rootfs tar in memory or writing to host disk.
func ImportTarFromUnixFS(
	ctx context.Context,
	engine world.Engine,
	dstObjKey string,
	srcRootRef *block.BlockRef,
	srcRelPath string,
	opts TarImportOptions,
) (*ImportedTree, error) {
	// Require valid engine, source UnixFS root ref, and tar file path.
	if engine == nil || srcRootRef == nil || srcRootRef.GetEmpty() {
		return nil, errors.Wrap(ErrSandboxFailed, "engine and source UnixFS root ref are required")
	}
	cleanSrc := strings.TrimPrefix(path.Clean("/"+srcRelPath), "/")
	if cleanSrc == "" || cleanSrc == "." {
		return nil, errors.Wrap(ErrInvalidPin, "source tar relative path is required")
	}
	ts := opts.Timestamp
	if ts.IsZero() {
		ts = time.Unix(deterministicTarEpoch, 0).UTC()
	}

	// Stream from srcRootRef into staged storage, which needs no World writer and
	// keeps the tree's blocks until dstObjKey refers to them.
	stage, err := engine.StageWorldState(ctx)
	if err != nil {
		return nil, err
	}
	defer stage.Release()
	res := &ImportedTree{KernelConfig: make(map[string]string)}
	driverSet := make(map[string]struct{})
	firmwareSet := make(map[string]struct{})
	if err := stage.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open a read-only UnixFS handle over the sandbox output tree.
		srcCs := cs.Clone()
		srcCs.SetRootRef(srcRootRef)
		rfs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, srcCs, nil)
		defer rfs.Release()
		srcHandle, err := unixfs.NewFSHandle(rfs)
		if err != nil {
			return err
		}
		defer srcHandle.Release()

		// Stream the tar file directly into the destination UnixFS tree.
		srcFile, err := unixfs_iofs.NewFS(ctx, srcHandle).Open(cleanSrc)
		if err != nil {
			return errors.Wrapf(ErrSandboxFailed, "open staged tar %q in UnixFS: %v", cleanSrc, err)
		}
		defer srcFile.Close() //nolint:errcheck
		tr, closeDecomp, err := openAutoTarReader(srcFile)
		if err != nil {
			return err
		}
		defer closeDecomp()
		return writeTarIntoCursor(ctx, cs, tr, opts, ts, res, driverSet, firmwareSet)
	}); err != nil {
		return nil, err
	}

	// Anchor and describe the finished tree.
	if err := anchorImportedTree(ctx, engine, dstObjKey, res.RootRef); err != nil {
		return nil, err
	}
	finalizeImportedTree(res, driverSet, firmwareSet)
	return res, nil
}

// ImportTarToUnixFS streams a plain, gzip, or zstd tar archive directly into a
// new UnixFS directory tree committed through engine under objKey, preserving
// files, directories, symlinks, and permissions while enforcing fail-closed
// ELF arch/ABI checks and bounded StageLimits without full-file buffering of
// large non-ELF rootfs files.
func ImportTarToUnixFS(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	archive io.Reader,
	opts TarImportOptions,
) (*ImportedTree, error) {
	// Require a valid World engine and open a decompressing tar reader.
	if engine == nil || archive == nil {
		return nil, errors.Wrap(ErrInvalidPin, "world engine and archive reader are required")
	}
	ts := opts.Timestamp
	if ts.IsZero() {
		ts = time.Unix(deterministicTarEpoch, 0).UTC()
	}
	tr, closeDecomp, err := openAutoTarReader(archive)
	if err != nil {
		return nil, err
	}
	defer closeDecomp()

	// Stream tar entries into staged storage, which needs no World writer and
	// keeps the tree's blocks until objKey refers to them.
	stage, err := engine.StageWorldState(ctx)
	if err != nil {
		return nil, err
	}
	defer stage.Release()
	res := &ImportedTree{
		KernelConfig: make(map[string]string),
	}
	driverSet := make(map[string]struct{})
	firmwareSet := make(map[string]struct{})
	if err := stage.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		return writeTarIntoCursor(ctx, cs, tr, opts, ts, res, driverSet, firmwareSet)
	}); err != nil {
		return nil, err
	}

	// Anchor the finished tree at objKey in a short write transaction.
	if err := anchorImportedTree(ctx, engine, objKey, res.RootRef); err != nil {
		return nil, err
	}

	// Finalize sorted drivers, firmware, ownership, and deterministic tree digest.
	finalizeImportedTree(res, driverSet, firmwareSet)
	return res, nil
}

// writeTarIntoCursor initializes an empty UnixFS root directory on cs, streams
// all entries from tr into it, and records the resulting root ref on res.
func writeTarIntoCursor(
	ctx context.Context,
	cs *bucket_lookup.Cursor,
	tr *tar.Reader,
	opts TarImportOptions,
	ts time.Time,
	res *ImportedTree,
	driverSet map[string]struct{},
	firmwareSet map[string]struct{},
) error {
	// Initialize an empty root directory block in storage.
	btx, bcs := cs.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)
	if _, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY); err != nil {
		return err
	}
	emptyRoot, _, err := btx.Write(ctx, true)
	if err != nil {
		return err
	}

	// Open a writable UnixFS handle over the new empty root directory.
	tree := cs.Clone()
	tree.SetRootRef(emptyRoot)
	wfs := unixfs_block_fs.NewWritableFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, tree)
	defer wfs.Release()
	rootHandle, err := unixfs.NewFSHandle(wfs)
	if err != nil {
		return err
	}
	defer rootHandle.Release()

	// Stream all validated tar entries into UnixFS and record the final root ref.
	if err := streamTarIntoHandle(ctx, rootHandle, tr, opts, ts, res, driverSet, firmwareSet); err != nil {
		return err
	}
	res.RootRef = tree.GetRef().GetRootRef().CloneVT()
	return nil
}

// anchorImportedTree points objKey at the staged tree rootRef in one write
// transaction. An empty key or an empty tree anchors nothing.
func anchorImportedTree(ctx context.Context, engine world.Engine, objKey string, rootRef *block.BlockRef) error {
	if strings.TrimSpace(objKey) == "" || rootRef == nil || rootRef.GetEmpty() {
		return nil
	}
	return world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		return anchorUnixFSObject(ctx, ws, objKey, rootRef)
	})
}

// anchorUnixFSObject attaches rootRef as a live World object under objKey so
// the imported UnixFS tree is retained and discoverable by Space consumers.
func anchorUnixFSObject(ctx context.Context, ws world.WorldState, objKey string, rootRef *block.BlockRef) error {
	// Point objKey's object block at rootRef via create or update.
	existing, exists, err := ws.GetObject(ctx, objKey)
	world.ReleaseObjectState(existing)
	if err != nil {
		return err
	}
	if !exists {
		obj, _, err := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
			bcs.SetRefAtCursor(rootRef.CloneVT(), true)
			return nil
		})
		world.ReleaseObjectState(obj)
		return err
	}
	_, _, err = world.AccessWorldObject(ctx, ws, objKey, true, func(bcs *block.Cursor) error {
		bcs.SetRefAtCursor(rootRef.CloneVT(), true)
		return nil
	})
	return err
}

// StoreBytesMapToUnixFS writes a deterministic map of relative paths to file
// bytes as an immutable UnixFS directory tree committed through engine.
func StoreBytesMapToUnixFS(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	files map[string][]byte,
	ts time.Time,
) (*block.BlockRef, error) {
	// Pack files into an in-memory deterministic tar and import into UnixFS.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if ts.IsZero() {
		ts = time.Unix(deterministicTarEpoch, 0).UTC()
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		clean := strings.TrimPrefix(path.Clean("/"+name), "/")
		data := files[name]
		hdr := &tar.Header{
			Name:    clean,
			Mode:    0o644,
			Size:    int64(len(data)),
			ModTime: ts,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	imported, err := ImportTarToUnixFS(ctx, engine, objKey, &buf, TarImportOptions{Timestamp: ts})
	if err != nil {
		return nil, err
	}
	return imported.RootRef, nil
}

// ReadUnixFSFile reads one regular file at relPath from rootRef inside ws
// bounded by DefaultMaxMetadataBytes.
func ReadUnixFSFile(ctx context.Context, ws world.WorldState, rootRef *block.BlockRef, relPath string) ([]byte, error) {
	return ReadUnixFSFileBounded(ctx, ws, rootRef, relPath, DefaultMaxMetadataBytes)
}

// ReadUnixFSFileBounded reads one regular file at relPath from rootRef inside
// ws up to maxBytes, failing closed with ErrArtifactTooLarge if exceeded.
func ReadUnixFSFileBounded(ctx context.Context, ws world.WorldState, rootRef *block.BlockRef, relPath string, maxBytes int64) ([]byte, error) {
	// Open a read-only UnixFS handle at rootRef and read bounded bytes.
	if ws == nil || rootRef == nil || rootRef.GetEmpty() {
		return nil, errors.Wrap(ErrMissingRequiredOutput, "world state and root ref are required")
	}
	clean := strings.TrimPrefix(path.Clean("/"+relPath), "/")
	var data []byte
	err := ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open a read-only UnixFS handle at rootRef.
		treeCs := cs.Clone()
		treeCs.SetRootRef(rootRef)
		rfs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer rfs.Release()
		h, err := unixfs.NewFSHandle(rfs)
		if err != nil {
			return err
		}
		defer h.Release()

		// Open and read the target file bounded by maxBytes.
		f, err := unixfs_iofs.NewFS(ctx, h).Open(clean)
		if err != nil {
			return err
		}
		defer f.Close() //nolint:errcheck
		data, err = ReadBounded(f, maxBytes, clean)
		return err
	})
	return data, err
}

// openAutoTarReader sniffs magic bytes to support plain tar, gzip, and zstd.
func openAutoTarReader(r io.Reader) (*tar.Reader, func(), error) {
	// Read the first 4 bytes to detect gzip (1f 8b) or zstd (28 b5 2f fd).
	var magic [4]byte
	n, err := io.ReadFull(r, magic[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, func() {}, err
	}
	combined := io.MultiReader(bytes.NewReader(magic[:n]), r)
	if n >= 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, gErr := gzip.NewReader(combined)
		if gErr != nil {
			return nil, func() {}, gErr
		}
		return tar.NewReader(gz), func() { _ = gz.Close() }, nil
	}
	if n >= 4 && magic[0] == 0x28 && magic[1] == 0xb5 && magic[2] == 0x2f && magic[3] == 0xfd {
		zr, zErr := zstd.NewReader(combined)
		if zErr != nil {
			return nil, func() {}, zErr
		}
		return tar.NewReader(zr), zr.Close, nil
	}
	return tar.NewReader(combined), func() {}, nil
}

// streamTarIntoHandle writes every tar entry into rootHandle while checking
// entry count limits, path safety, ELF arch/ABI, kernel modules, configs,
// firmware, and services.
func streamTarIntoHandle(
	ctx context.Context,
	rootHandle *unixfs.FSHandle,
	tr *tar.Reader,
	opts TarImportOptions,
	ts time.Time,
	res *ImportedTree,
	driverSet map[string]struct{},
	firmwareSet map[string]struct{},
) error {
	// Resolve effective bounded limits and iterate through every tar entry.
	limits := opts.Limits.Effective()
	entryCount := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return errors.Wrap(err, "read staged tar entry")
		}
		entryCount++
		if entryCount > limits.MaxEntryCount {
			return errors.Wrapf(ErrArtifactTooLarge, "staged tar exceeds max entry count %d", limits.MaxEntryCount)
		}
		clean, err := sanitizeTarPath(hdr.Name)
		if err != nil {
			return err
		}
		if clean == "" {
			continue
		}
		pkgOwner := opts.DefaultPackage
		if mapped, ok := opts.PathPackageOwners[clean]; ok && mapped != "" {
			pkgOwner = mapped
		}
		if err := importSingleTarEntry(ctx, rootHandle, tr, hdr, clean, pkgOwner, opts, limits, ts, res, driverSet, firmwareSet); err != nil {
			return err
		}
	}
}

// importSingleTarEntry handles one directory, regular file, or symlink entry.
func importSingleTarEntry(
	ctx context.Context,
	rootHandle *unixfs.FSHandle,
	tr *tar.Reader,
	hdr *tar.Header,
	clean string,
	pkgOwner string,
	opts TarImportOptions,
	limits StageLimits,
	ts time.Time,
	res *ImportedTree,
	driverSet map[string]struct{},
	firmwareSet map[string]struct{},
) error {
	// Dispatch by tar entry type; reject special device nodes and FIFOs.
	switch hdr.Typeflag {
	case tar.TypeDir:
		perm := os.FileMode(uint32(hdr.Mode & 0o777))
		if perm == 0 {
			perm = 0o755
		}
		if err := rootHandle.MkdirAllPath(ctx, clean, perm, ts); err != nil {
			return errors.Wrapf(err, "mkdir %s", clean)
		}
		res.FileOwners = append(res.FileOwners, FileOwnership{
			Path:     clean,
			Provider: opts.Provider,
			Package:  pkgOwner,
			IsDir:    true,
			Mode:     uint32(perm),
		})
		return nil

	case tar.TypeSymlink:
		return importTarSymlink(ctx, rootHandle, hdr, clean, pkgOwner, opts, ts, res)

	case tar.TypeReg:
		return importTarRegularFile(ctx, rootHandle, tr, hdr, clean, pkgOwner, opts, limits, ts, res, driverSet, firmwareSet)

	case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
		return nil

	default:
		return errors.Wrapf(ErrReconciliationFailed, "unsupported special tar entry %q (type %d)", clean, hdr.Typeflag)
	}
}

// importTarSymlink creates one symlink inside rootHandle preserving target.
func importTarSymlink(
	ctx context.Context,
	rootHandle *unixfs.FSHandle,
	hdr *tar.Header,
	clean string,
	pkgOwner string,
	opts TarImportOptions,
	ts time.Time,
	res *ImportedTree,
) error {
	// Ensure parent directory exists and split symlink target into UnixFS path parts.
	parent, base, err := ensureParentHandle(ctx, rootHandle, clean, ts)
	if err != nil {
		return err
	}
	defer parent.Release()
	targetIsAbs := strings.HasPrefix(hdr.Linkname, "/")
	trimmed := strings.TrimPrefix(hdr.Linkname, "/")

	// Write the symlink into UnixFS and record its ownership metadata.
	parts := strings.Split(trimmed, "/")
	if len(parts) == 1 && parts[0] == "" {
		parts = []string{"."}
	}
	if err := parent.Symlink(ctx, false, base, parts, targetIsAbs, ts); err != nil {
		return errors.Wrapf(err, "symlink %s -> %s", clean, hdr.Linkname)
	}
	res.FileCount++
	res.FileOwners = append(res.FileOwners, FileOwnership{
		Path:          clean,
		Provider:      opts.Provider,
		Package:       pkgOwner,
		IsSymlink:     true,
		SymlinkTarget: hdr.Linkname,
		Mode:          0o777,
	})
	return nil
}

// importTarRegularFile streams one regular file to UnixFS enforcing bounded
// size limits. Non-ELF, non-config files stream directly via io.TeeReader into
// UnixFS without full-file buffering in RAM; ELF binaries and kernel config
// files undergo bounded inspection up to limits.MaxELFInspectBytes /
// limits.MaxMetadataBytes.
func importTarRegularFile(
	ctx context.Context,
	rootHandle *unixfs.FSHandle,
	tr *tar.Reader,
	hdr *tar.Header,
	clean string,
	pkgOwner string,
	opts TarImportOptions,
	limits StageLimits,
	ts time.Time,
	res *ImportedTree,
	driverSet map[string]struct{},
	firmwareSet map[string]struct{},
) error {
	// Reject negative or over-limit single-file and cumulative sizes up front.
	if hdr.Size < 0 || hdr.Size > limits.MaxFileBytes {
		return errors.Wrapf(ErrArtifactTooLarge, "file %q size %d exceeds max file limit %d", clean, hdr.Size, limits.MaxFileBytes)
	}
	if res.TotalBytes+hdr.Size > limits.MaxTotalBytes {
		return errors.Wrapf(ErrArtifactTooLarge, "file %q exceeds max total staged bytes %d", clean, limits.MaxTotalBytes)
	}

	// Peek up to 4 magic bytes to identify ELF files without buffering large data.
	var magic [4]byte
	nMagic, err := io.ReadFull(tr, magic[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.Wrapf(err, "peek tar file %s", clean)
	}
	combined := io.MultiReader(bytes.NewReader(magic[:nMagic]), tr)
	isELF := nMagic == 4 && bytes.Equal(magic[:], []byte{0x7f, 'E', 'L', 'F'})
	isKCfg := isKernelConfigPath(clean)

	// Open the parent UnixFS directory and stream or inspect with strict bounds.
	parent, base, err := ensureParentHandle(ctx, rootHandle, clean, ts)
	if err != nil {
		return err
	}
	defer parent.Release()
	perm := os.FileMode(uint32(hdr.Mode & 0o777))
	if perm == 0 {
		perm = 0o644
	}
	digest, writtenLen, err := writeBoundedTarFile(ctx, parent, base, clean, hdr.Size, perm, ts, combined, isELF, isKCfg, opts, limits, res)
	if err != nil {
		return err
	}

	// Record path-based kernel metadata, firmware, services, and ownership.
	recordPathMetadata(clean, res, driverSet, firmwareSet)
	res.FileCount++
	res.TotalBytes += writtenLen
	res.FileOwners = append(res.FileOwners, FileOwnership{
		Path:     clean,
		Provider: opts.Provider,
		Package:  pkgOwner,
		Size:     writtenLen,
		Mode:     uint32(perm),
		SHA256:   digest,
	})
	return nil
}

// writeBoundedTarFile either inspects and writes bounded ELF/kernel-config
// bytes or streams ordinary files directly into UnixFS through an on-the-fly
// SHA-256 TeeReader using constant buffer memory.
func writeBoundedTarFile(
	ctx context.Context,
	parent *unixfs.FSHandle,
	base string,
	clean string,
	declaredSize int64,
	perm os.FileMode,
	ts time.Time,
	src io.Reader,
	isELF bool,
	isKCfg bool,
	opts TarImportOptions,
	limits StageLimits,
	res *ImportedTree,
) (string, int64, error) {
	// Inspect ELF binaries and kernel config files under strict memory bounds.
	if isELF || isKCfg {
		capBytes := limits.MaxMetadataBytes
		if isELF {
			capBytes = limits.MaxELFInspectBytes
		}
		data, err := ReadBounded(src, capBytes, clean)
		if err != nil {
			return "", 0, err
		}
		if isELF {
			if err := inspectELFData(clean, data, opts, res); err != nil {
				return "", 0, err
			}
		}
		if isKCfg {
			maps.Copy(res.KernelConfig, ParseKernelConfig(data))
		}
		sum := sha256.Sum256(data)
		if err := parent.MknodWithContent(ctx, base, unixfs.NewFSCursorNodeType_File(), int64(len(data)), bytes.NewReader(data), perm, ts); err != nil {
			return "", 0, errors.Wrapf(err, "write unixfs file %s", clean)
		}
		return hex.EncodeToString(sum[:]), int64(len(data)), nil
	}

	// Stream non-ELF regular files directly into UnixFS computing SHA-256 on the fly.
	h := sha256.New()
	limited := io.LimitReader(src, declaredSize)
	tee := io.TeeReader(limited, h)
	if err := parent.MknodWithContent(ctx, base, unixfs.NewFSCursorNodeType_File(), declaredSize, tee, perm, ts); err != nil {
		return "", 0, errors.Wrapf(err, "stream unixfs file %s", clean)
	}
	return hex.EncodeToString(h.Sum(nil)), declaredSize, nil
}

// isKernelConfigPath reports whether clean names a Linux kernel config file.
func isKernelConfigPath(clean string) bool {
	base := path.Base(clean)
	if strings.HasPrefix(base, "config-") || clean == "boot/config" || clean == "linux.config" || clean == ".config" {
		return true
	}
	return base == "config" && (strings.HasPrefix(clean, "usr/lib/modules/") || strings.HasPrefix(clean, "lib/modules/"))
}

// inspectELFData runs fail-closed ELF arch, ABI, and module vermagic checks.
func inspectELFData(clean string, data []byte, opts TarImportOptions, res *ImportedTree) error {
	// Verify ELF architecture and PT_INTERP userspace ABI against opts.
	info, err := VerifyELFMatchesTarget(clean, data, opts.ExpectedArch, opts.ExpectedABI)
	if err != nil {
		return err
	}
	if res.DetectedArch == "" {
		res.DetectedArch = info.Arch
	}
	if !info.IsKernelModule && info.ABI != ABIStatic && res.DetectedABI == "" {
		res.DetectedABI = info.ABI
	}
	if info.IsKernelModule && info.Vermagic != "" {
		if pathRel := DetectKernelReleaseFromPath(clean); pathRel != "" && info.Vermagic != pathRel {
			return errors.Wrapf(ErrKernelModuleMismatch, "module %s vermagic %q does not match directory release %q", clean, info.Vermagic, pathRel)
		}
		if res.KernelRelease == "" {
			res.KernelRelease = info.Vermagic
		}
	}
	return nil
}

// recordPathMetadata captures kernel release, modules, firmware, and services
// derived from clean without buffering file contents.
func recordPathMetadata(clean string, res *ImportedTree, driverSet, firmwareSet map[string]struct{}) {
	// Extract kernel release, .ko driver names, firmware paths, and init services.
	if rel := DetectKernelReleaseFromPath(clean); rel != "" && res.KernelRelease == "" {
		res.KernelRelease = rel
	}
	if modName, ok := DetectModuleNameFromPath(clean); ok {
		driverSet[modName] = struct{}{}
	}
	if strings.HasPrefix(clean, "lib/firmware/") || strings.HasPrefix(clean, "usr/lib/firmware/") || strings.HasPrefix(clean, "firmware/") {
		firmwareSet[clean] = struct{}{}
	}
	if svc, ok := detectServiceFromPath(clean); ok {
		res.Services = append(res.Services, svc)
	}
}

// detectServiceFromPath identifies systemd, OpenRC, or SysV service units.
func detectServiceFromPath(clean string) (ServiceUnit, bool) {
	// Detect systemd service units.
	if strings.HasSuffix(clean, ".service") && (strings.Contains(clean, "systemd/system/")) {
		return ServiceUnit{
			Name:             path.Base(clean),
			InitSystem:       "systemd",
			Path:             clean,
			EnabledByDefault: strings.Contains(clean, ".wants/"),
		}, true
	}

	// Detect OpenRC runlevel/init.d scripts.
	if strings.HasPrefix(clean, "etc/init.d/") || strings.HasPrefix(clean, "etc/runlevels/") {
		return ServiceUnit{
			Name:             path.Base(clean),
			InitSystem:       "openrc",
			Path:             clean,
			EnabledByDefault: strings.HasPrefix(clean, "etc/runlevels/"),
		}, true
	}
	return ServiceUnit{}, false
}

// ensureParentHandle creates any missing ancestor directories for clean and
// returns a released-by-caller handle to the parent directory plus leaf name.
func ensureParentHandle(ctx context.Context, rootHandle *unixfs.FSHandle, clean string, ts time.Time) (*unixfs.FSHandle, string, error) {
	// Return a cloned root reference when clean is at top level.
	dir := path.Dir(clean)
	base := path.Base(clean)
	if dir == "." || dir == "" {
		h, _, err := rootHandle.LookupPath(ctx, "")
		return h, base, err
	}
	if err := rootHandle.MkdirAllPath(ctx, dir, 0o755, ts); err != nil {
		return nil, "", errors.Wrapf(err, "mkdir parent %s", dir)
	}
	parent, _, err := rootHandle.LookupPath(ctx, dir)
	if err != nil {
		return nil, "", errors.Wrapf(err, "lookup parent %s", dir)
	}
	return parent, base, nil
}

// sanitizeTarPath rejects path traversal components ("..") and returns a clean
// slash-separated root-relative path.
func sanitizeTarPath(raw string) (string, error) {
	// Reject explicit parent-directory traversal before path cleaning.
	trimmed := strings.TrimSpace(raw)
	if slices.Contains(strings.Split(trimmed, "/"), "..") {
		return "", errors.Wrapf(ErrHostRootForbidden, "tar entry %q attempts path traversal", raw)
	}
	clean := strings.TrimPrefix(path.Clean("/"+trimmed), "/")
	if clean == "." {
		return "", nil
	}
	return clean, nil
}

// finalizeImportedTree sorts metadata slices and computes the canonical SHA-256
// digest over all imported entries.
func finalizeImportedTree(res *ImportedTree, driverSet, firmwareSet map[string]struct{}) {
	// Sort drivers, firmware, services, and ownership entries deterministically.
	res.DetectedDrivers = slices.Sorted(maps.Keys(driverSet))
	res.DetectedFirmware = slices.Sorted(maps.Keys(firmwareSet))
	slices.SortFunc(res.Services, func(a, b ServiceUnit) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Path, b.Path))
	})
	slices.SortFunc(res.FileOwners, func(a, b FileOwnership) int {
		return cmp.Compare(a.Path, b.Path)
	})

	// Compute deterministic SHA-256 manifest digest over sorted file entries.
	h := sha256.New()
	for _, fo := range res.FileOwners {
		_, _ = h.Write([]byte(
			fo.Path + "\x00" +
				strconv.FormatBool(fo.IsDir) + "\x00" +
				strconv.FormatBool(fo.IsSymlink) + "\x00" +
				fo.SymlinkTarget + "\x00" +
				strconv.FormatInt(fo.Size, 10) + "\x00" +
				strconv.FormatUint(uint64(fo.Mode), 8) + "\x00" +
				fo.SHA256 + "\x00",
		))
	}
	res.ManifestDigest = hex.EncodeToString(h.Sum(nil))
}
