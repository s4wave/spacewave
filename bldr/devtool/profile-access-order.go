//go:build !js

package devtool

import (
	"context"
	stderrors "errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	packfile_order "github.com/s4wave/spacewave/db/packfile/order"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/sirupsen/logrus"
)

var dynamicImportPattern = regexp.MustCompile("import\\(\\s*[\"'`]([^\"'`]+)[\"'`]\\s*\\)")

// BuildProfileAccessOrderCommand builds the profile-access-order command.
func (a *DevtoolArgs) BuildProfileAccessOrderCommand() *cli.Command {
	return &cli.Command{
		Name:  "profile-access-order",
		Usage: "record manifest startup file access order",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "manifest",
				Usage:       "manifest ID to profile",
				Value:       a.AccessOrderManifestID,
				Destination: &a.AccessOrderManifestID,
			},
			&cli.StringFlag{
				Name:        "platform",
				Usage:       "manifest platform ID to profile",
				Value:       a.AccessOrderPlatformID,
				Destination: &a.AccessOrderPlatformID,
			},
			&cli.StringFlag{
				Name:        "output",
				Aliases:     []string{"o"},
				Usage:       "access-order .bin output path",
				Value:       a.AccessOrderOutputPath,
				Destination: &a.AccessOrderOutputPath,
			},
		},
		Action: func(c *cli.Context) error {
			return a.ExecuteProfileAccessOrder(c.Context)
		},
	}
}

// ExecuteProfileAccessOrder records startup access order for one built manifest.
func (a *DevtoolArgs) ExecuteProfileAccessOrder(ctx context.Context) (err error) {
	// Initialize the devtool repository root and state directory.
	le := a.logger
	repoRoot, stateDir, err := a.InitRepoRoot()
	if err != nil {
		return err
	}

	// Build the devtool bus and release it when profiling completes.
	b, err := BuildDevtoolBus(ctx, le, repoRoot, stateDir, false, nil)
	if err != nil {
		return err
	}
	defer b.Release()

	// Resolve the manifest and platform ids from the flags.
	manifestID := a.AccessOrderManifestID
	if manifestID == "" {
		manifestID = "spacewave-browser"
	}
	platformID := a.AccessOrderPlatformID
	if platformID == "" {
		platformID = "web/js/wasm"
	}

	// Collect the built manifests matching the manifest and platform ids.
	manifests, manifestErrs, err := b.CollectManifests(ctx, manifestID, []string{platformID})
	if err != nil {
		return err
	}
	if len(manifests) == 0 {
		if len(manifestErrs) != 0 {
			return errors.Wrap(manifestErrs[0], "collect manifest")
		}
		return errors.Errorf("manifest not found: %s %s", manifestID, platformID)
	}

	// Resolve the output path and create its directory.
	outPath := a.AccessOrderOutputPath
	if outPath == "" {
		outPath = filepath.Join(stateDir, "access-order", accessOrderFilename(manifestID, platformID))
	}
	if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(repoRoot, outPath)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return errors.Wrap(err, "create access-order output directory")
	}

	// Record the startup access order for the first collected manifest.
	record, err := b.profileManifestAccessOrder(ctx, le, manifests[0].ManifestRef)
	if err != nil {
		return err
	}

	// Write the record to the output file.
	if record == nil {
		return errors.New("profile did not produce an access-order record")
	}
	return packfile_order.WriteAccessOrderRecordFile(outPath, record)
}

// profileManifestAccessOrder records startup reads from a manifest in the devtool World.
func (d *DevtoolBus) profileManifestAccessOrder(ctx context.Context, le *logrus.Entry, ref *bucket.ObjectRef) (*packfile_order.AccessOrderRecord, error) {
	// Read the manifest and record the startup access order of its files.
	var record *packfile_order.AccessOrderRecord
	err := bldr_manifest_world.AccessManifest(
		ctx,
		le,
		d.worldState.AccessWorldState,
		ref,
		func(
			ctx context.Context,
			bls *bucket_lookup.Cursor,
			bcs *block.Cursor,
			manifest *bldr_manifest.Manifest,
			distFS *unixfs.FSHandle,
			assetsFS *unixfs.FSHandle,
		) error {
			next, err := buildStartupAccessOrderRecord(ctx, bls, manifest, ref.GetRootRef(), distFS, assetsFS)
			record = next
			return err
		},
	)
	return record, err
}

// buildStartupAccessOrderRecord records the file and block accesses used at startup.
func buildStartupAccessOrderRecord(
	ctx context.Context,
	bls *bucket_lookup.Cursor,
	manifest *bldr_manifest.Manifest,
	manifestRoot *block.BlockRef,
	distFS *unixfs.FSHandle,
	assetsFS *unixfs.FSHandle,
) (*packfile_order.AccessOrderRecord, error) {
	// Record the entrypoint, dynamic imports, and asset root accesses.
	meta := manifest.GetMeta()
	r := newStartupAccessRecorder()
	entrypoint := manifest.GetEntrypoint()
	if entrypoint != "" {
		r.add(packfile_order.AccessOrderFilesystem_ACCESS_ORDER_FILESYSTEM_DIST, entrypoint, packfile_order.AccessOrderReason_ACCESS_ORDER_REASON_ENTRYPOINT, entrypoint)
	}

	// Record the dynamic imports reachable from the dist tree.
	if err := recordDynamicImports(ctx, r, distFS, entrypoint); err != nil {
		return nil, err
	}

	// Record the asset root directory entries.
	if err := recordAssetRoot(ctx, r, assetsFS); err != nil {
		return nil, err
	}

	// Assemble the record and resolve each entry's block references.
	record := &packfile_order.AccessOrderRecord{
		ManifestId:      meta.GetManifestId(),
		PlatformId:      meta.GetPlatformId(),
		BuildType:       meta.GetBuildType(),
		ManifestRootRef: manifestRoot.Clone(),
		ManifestRev:     meta.GetRev(),
		Entries:         r.entries,
	}
	if err := resolveStartupAccessRefs(ctx, bls, manifest, record); err != nil {
		return nil, err
	}
	return record, nil
}

func resolveStartupAccessRefs(ctx context.Context, bls *bucket_lookup.Cursor, manifest *bldr_manifest.Manifest, record *packfile_order.AccessOrderRecord) error {
	// Select each entry's filesystem root from the manifest.
	for _, entry := range record.GetEntries() {
		var rootRef *block.BlockRef
		switch entry.GetFilesystem() {
		case packfile_order.AccessOrderFilesystem_ACCESS_ORDER_FILESYSTEM_DIST:
			rootRef = manifest.GetDistFsRef()
		case packfile_order.AccessOrderFilesystem_ACCESS_ORDER_FILESYSTEM_ASSETS:
			rootRef = manifest.GetAssetsFsRef()
		default:
			continue
		}
		// Resolve the entry's path to its block references.
		refs, ok, err := startupAccessPathRefs(ctx, bls, rootRef, entry.GetPath())
		if err != nil {
			return errors.Wrap(err, "resolve access-order path refs")
		}
		if ok {
			entry.ResolvedRefs = refs
		}
	}
	return nil
}

func startupAccessPathRefs(ctx context.Context, bls *bucket_lookup.Cursor, rootRef *block.BlockRef, fpath string) ([]*block.BlockRef, bool, error) {
	// Open the filesystem tree at the root reference.
	if rootRef == nil || rootRef.GetEmpty() {
		return nil, false, nil
	}
	_, bcs := bls.BuildTransactionAtRef(nil, rootRef)
	ftree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
	if err != nil {
		return nil, false, err
	}

	// Walk each path component to the target node.
	for part := range strings.SplitSeq(path.Clean(strings.TrimPrefix(fpath, "/")), "/") {
		if part == "." || part == "" {
			continue
		}
		next, _, err := ftree.LookupFollowDirent(part)
		if err != nil {
			return nil, false, err
		}
		if next == nil {
			return nil, false, nil
		}
		ftree = next
	}

	// Walk the target node's blocks and collect unique references.
	seen := make(map[string]struct{})
	var refs []*block.BlockRef
	xfrm := bls.GetTransformer()
	if xfrm == nil {
		xfrm = block_transform.NewTransformerWithSteps(nil)
	}
	err = bucket_lookup.WalkObjectBlocks(
		ctx,
		bucket_lookup.NewWalkObjectBlocksWithRef(ftree.GetCursorRef(), unixfs_block.NewFSNodeBlock),
		func(ent *bucket_lookup.WalkObjectBlocksEntry) (bool, error) {
			// Skip walk errors and non-reference entries.
			if ent.Err != nil {
				return false, ent.Err
			}
			if ent.IsSubBlock || !ent.Found || ent.Ref == nil || ent.Ref.GetEmpty() || len(ent.Data) == 0 {
				return true, nil
			}

			// Collect each unique block reference once.
			key := ent.Ref.MarshalString()
			if _, ok := seen[key]; ok {
				return true, nil
			}
			seen[key] = struct{}{}
			refs = append(refs, ent.Ref.CloneVT())
			return true, nil
		},
		bls.GetBlockStore(),
		xfrm,
		1,
		true,
	)
	if err != nil {
		return nil, false, err
	}
	return refs, len(refs) != 0, nil
}

type startupAccessRecorder struct {
	entries []*packfile_order.AccessOrderEntry
	byKey   map[string]*packfile_order.AccessOrderEntry
}

func newStartupAccessRecorder() *startupAccessRecorder {
	return &startupAccessRecorder{byKey: make(map[string]*packfile_order.AccessOrderEntry)}
}

func (r *startupAccessRecorder) add(filesystem packfile_order.AccessOrderFilesystem, fpath string, reason packfile_order.AccessOrderReason, detail string) {
	// Skip empty paths after normalizing the record path.
	fpath = path.Clean(strings.TrimPrefix(fpath, "./"))
	if fpath == "." || fpath == "" {
		return
	}

	// Count a repeat access on the existing entry.
	key := filesystem.String() + "\x00" + fpath + "\x00" + reason.String()
	if entry := r.byKey[key]; entry != nil {
		entry.AccessCount++
		return
	}

	// Append a new entry with the next ordinal.
	entry := &packfile_order.AccessOrderEntry{
		Ordinal:      uint64(len(r.entries)),
		Filesystem:   filesystem,
		Path:         fpath,
		Reason:       reason,
		ReasonDetail: detail,
		AccessCount:  1,
	}
	r.entries = append(r.entries, entry)
	r.byKey[key] = entry
}

func recordDynamicImports(ctx context.Context, r *startupAccessRecorder, distFS *unixfs.FSHandle, entrypoint string) error {
	// Record the entrypoint module and its dynamic imports.
	if entrypoint != "" {
		if err := recordDynamicImportsFromFile(ctx, r, distFS, entrypoint); err != nil {
			return err
		}
	}

	// Record the runtime worker modules and their dynamic imports.
	workerPaths, err := listRuntimeWorkerPaths(ctx, distFS)
	if err != nil {
		return err
	}
	for _, workerPath := range workerPaths {
		r.add(packfile_order.AccessOrderFilesystem_ACCESS_ORDER_FILESYSTEM_DIST, workerPath, packfile_order.AccessOrderReason_ACCESS_ORDER_REASON_ENTRYPOINT, "worker")
		if err := recordDynamicImportsFromFile(ctx, r, distFS, workerPath); err != nil {
			return err
		}
	}

	// Record every chunk module as a dynamic import access.
	chunkPaths, err := listChunkModulePaths(ctx, distFS)
	if err != nil {
		return err
	}
	for _, chunkPath := range chunkPaths {
		r.add(
			packfile_order.AccessOrderFilesystem_ACCESS_ORDER_FILESYSTEM_DIST, chunkPath,
			packfile_order.AccessOrderReason_ACCESS_ORDER_REASON_DYNAMIC_IMPORT, chunkPath,
		)
	}
	return nil
}

func recordDynamicImportsFromFile(ctx context.Context, r *startupAccessRecorder, distFS *unixfs.FSHandle, filePath string) error {
	// Read the module file, ignoring a missing path.
	fileHandle, _, err := distFS.LookupPath(ctx, filePath)
	if err != nil {
		if stderrors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return errors.Wrap(err, "lookup startup module")
	}
	defer fileHandle.Release()

	// Read the module contents and resolve its dynamic imports.
	dat, err := unixfs.ReadFile(ctx, fileHandle)
	if err != nil {
		return errors.Wrap(err, "read startup module")
	}

	// Resolve each dynamic import specifier against the module directory.
	baseDir := path.Dir(filePath)
	for _, match := range dynamicImportPattern.FindAllStringSubmatch(string(dat), -1) {
		specifier := match[1]
		modulePath := specifier
		if suffix := strings.IndexAny(modulePath, "?#"); suffix >= 0 {
			modulePath = modulePath[:suffix]
		}
		resolvedPath := path.Clean(path.Join(baseDir, modulePath))

		// Record only relative chunk module specifiers.
		if path.Ext(modulePath) != ".mjs" ||
			strings.HasPrefix(modulePath, "/") ||
			strings.HasPrefix(resolvedPath, "../") ||
			!strings.HasPrefix(resolvedPath, "chunks/") && !strings.Contains(resolvedPath, "/chunks/") {
			continue
		}
		r.add(
			packfile_order.AccessOrderFilesystem_ACCESS_ORDER_FILESYSTEM_DIST, resolvedPath,
			packfile_order.AccessOrderReason_ACCESS_ORDER_REASON_DYNAMIC_IMPORT, specifier,
		)
	}
	return nil
}

func recordAssetRoot(ctx context.Context, r *startupAccessRecorder, assetsFS *unixfs.FSHandle) error {
	// Record every entry of the assets root directory.
	if assetsFS == nil {
		return nil
	}
	entries, err := readDirNames(ctx, assetsFS, "")
	if err != nil {
		if stderrors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, name := range entries {
		r.add(packfile_order.AccessOrderFilesystem_ACCESS_ORDER_FILESYSTEM_ASSETS, name, packfile_order.AccessOrderReason_ACCESS_ORDER_REASON_ASSET, "asset root")
	}
	return nil
}

func listRuntimeWorkerPaths(ctx context.Context, distFS *unixfs.FSHandle) ([]string, error) {
	// Collect the runtime worker module paths from the dist tree.
	var paths []string
	err := walkManifestFiles(ctx, distFS, "", func(fpath string) {
		switch path.Base(fpath) {
		case "runtime-goscript.mjs":
			paths = append(paths, fpath)
		}
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	return paths, nil
}

func listChunkModulePaths(ctx context.Context, distFS *unixfs.FSHandle) ([]string, error) {
	// Collect the chunk module paths from the dist tree.
	var paths []string
	err := walkManifestFiles(ctx, distFS, "", func(fpath string) {
		if strings.HasSuffix(fpath, ".mjs") && (strings.HasPrefix(fpath, "chunks/") || strings.Contains(fpath, "/chunks/")) {
			paths = append(paths, fpath)
		}
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	return paths, nil
}

func walkManifestFiles(ctx context.Context, root *unixfs.FSHandle, dirPath string, cb func(string)) error {
	// Open the walk directory, ignoring a missing path.
	dir := root
	if dirPath != "" {
		var err error
		dir, _, err = root.LookupPath(ctx, dirPath)
		if err != nil {
			if stderrors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		defer dir.Release()
	}

	// Get the directory operations for the walk.
	_, ops, err := dir.GetOps(ctx)
	if err != nil {
		return err
	}
	return ops.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		// Recurse into directories and report each file path.
		if ent.GetName() == "" {
			return nil
		}
		fpath := path.Join(dirPath, ent.GetName())
		if ent.GetIsDirectory() {
			return walkManifestFiles(ctx, root, fpath, cb)
		}
		if ent.GetIsFile() {
			cb(fpath)
		}
		return nil
	})
}

func readDirNames(ctx context.Context, root *unixfs.FSHandle, dirPath string) ([]string, error) {
	// Open the directory to list.
	dir := root
	if dirPath != "" {
		var err error
		dir, _, err = root.LookupPath(ctx, dirPath)
		if err != nil {
			return nil, err
		}
		defer dir.Release()
	}

	// Collect and sort the directory entry names.
	_, ops, err := dir.GetOps(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	if err := ops.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		if ent.GetName() != "" {
			names = append(names, ent.GetName())
		}
		return nil
	}); err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}

func accessOrderFilename(manifestID, platformID string) string {
	repl := strings.NewReplacer("/", "-", " ", "-", "\t", "-")
	return repl.Replace(manifestID+"-"+platformID) + ".bin"
}
