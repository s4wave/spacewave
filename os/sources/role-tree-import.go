package os_sources

import (
	"archive/tar"
	"context"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/s4wave/spacewave/db/world"
)

// roleTreeSlot holds the writable UnixFS state and accumulated metadata for
// one OutputRole while streaming a sandbox-produced tar into disjoint trees.
type roleTreeSlot struct {
	// tree tracks the writable UnixFS root cursor for this role.
	tree *bucket_lookup.Cursor
	// wfs is the writable UnixFS filesystem backing rootHandle.
	wfs *unixfs_block_fs.FS
	// rootHandle is the open root directory handle for this role tree.
	rootHandle *unixfs.FSHandle
	// res collects file counts, sizes, ELF/kernel metadata, and FileOwners.
	res *ImportedTree
	// driverSet deduplicates detected kernel module driver names for this role.
	driverSet map[string]struct{}
	// firmwareSet deduplicates detected firmware paths for this role.
	firmwareSet map[string]struct{}
}

// release frees the UnixFS handle and underlying writable filesystem.
func (s *roleTreeSlot) release() {
	if s == nil {
		return
	}
	if s.rootHandle != nil {
		s.rootHandle.Release()
	}
	if s.wfs != nil {
		s.wfs.Release()
	}
}

// openRoleTreeSlot initializes an empty UnixFS directory root block and opens
// a writable handle for one OutputRole inside the active storage transaction.
func openRoleTreeSlot(ctx context.Context, cs *bucket_lookup.Cursor) (*roleTreeSlot, error) {
	// Commit an empty root directory block to anchor this role's UnixFS tree.
	btx, bcs := cs.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)
	if _, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY); err != nil {
		return nil, err
	}
	emptyRoot, _, err := btx.Write(ctx, true)
	if err != nil {
		return nil, err
	}

	// Open a writable UnixFS filesystem and root directory handle over emptyRoot.
	tree := cs.Clone()
	tree.SetRootRef(emptyRoot)
	wfs := unixfs_block_fs.NewWritableFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, tree)
	rootHandle, err := unixfs.NewFSHandle(wfs)
	if err != nil {
		wfs.Release()
		return nil, err
	}
	return &roleTreeSlot{
		tree:        tree,
		wfs:         wfs,
		rootHandle:  rootHandle,
		res:         &ImportedTree{KernelConfig: make(map[string]string)},
		driverSet:   make(map[string]struct{}),
		firmwareSet: make(map[string]struct{}),
	}, nil
}

// ImportRoleTreesFromUnixFS streams a tar archive stored at srcRelPath inside
// srcRootRef in one pass and partitions entries via classify into distinct,
// anchored UnixFS directory trees for each owned OutputRole in roleObjKeys.
// Entries classified into an unowned role are skipped without writing to any
// tree, and every owned role must receive at least one regular file or symlink
// or the transaction fails closed with ErrMissingRequiredOutput.
func ImportRoleTreesFromUnixFS(
	ctx context.Context,
	engine world.Engine,
	srcRootRef *block.BlockRef,
	srcRelPath string,
	roleObjKeys map[OutputRole]string,
	classify func(clean string) OutputRole,
	opts TarImportOptions,
) (map[OutputRole]*ImportedTree, error) {
	// Validate engine, source UnixFS root ref, tar path, role map, and classifier.
	if engine == nil || srcRootRef == nil || srcRootRef.GetEmpty() {
		return nil, errors.Wrap(ErrSandboxFailed, "engine and source UnixFS root ref are required")
	}
	cleanSrc := strings.TrimPrefix(path.Clean("/"+srcRelPath), "/")
	if cleanSrc == "" || cleanSrc == "." {
		return nil, errors.Wrap(ErrInvalidPin, "source tar relative path is required")
	}
	if len(roleObjKeys) == 0 || classify == nil {
		return nil, errors.Wrap(ErrInvalidPin, "owned role object keys and classifier are required")
	}
	ts := opts.Timestamp
	if ts.IsZero() {
		ts = time.Unix(deterministicTarEpoch, 0).UTC()
	}

	// Stream the staged archive once into disjoint per-role UnixFS trees. Staged
	// storage needs no World writer and keeps the blocks until they are anchored.
	stage, err := engine.StageWorldState(ctx)
	if err != nil {
		return nil, err
	}
	defer stage.Release()
	roles := slices.Sorted(maps.Keys(roleObjKeys))
	slots := make(map[OutputRole]*roleTreeSlot, len(roles))
	if err := stage.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		return importRoleSlotsInCursor(ctx, cs, srcRootRef, cleanSrc, roles, slots, classify, opts, ts)
	}); err != nil {
		return nil, err
	}

	// Require every owned role to contain real files.
	for _, role := range roles {
		slot := slots[role]
		if slot == nil || slot.res.FileCount == 0 || slot.res.RootRef == nil || slot.res.RootRef.GetEmpty() {
			return nil, errors.Wrapf(ErrMissingRequiredOutput, "staged archive %q produced no files for owned role %s", cleanSrc, role)
		}
	}

	// Anchor every role's tree in one short write transaction.
	err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		for _, role := range roles {
			if objKey := strings.TrimSpace(roleObjKeys[role]); objKey != "" {
				if err := anchorUnixFSObject(ctx, ws, objKey, slots[role].res.RootRef); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Finalize deterministic digests and metadata for every owned role tree.
	out := make(map[OutputRole]*ImportedTree, len(roles))
	for _, role := range roles {
		slot := slots[role]
		finalizeImportedTree(slot.res, slot.driverSet, slot.firmwareSet)
		out[role] = slot.res
	}
	return out, nil
}

// importRoleSlotsInCursor opens the read-only staged tar, allocates one
// roleTreeSlot per owned role, streams every tar entry into its classified
// slot, and captures each slot's final UnixFS root BlockRef.
func importRoleSlotsInCursor(
	ctx context.Context,
	cs *bucket_lookup.Cursor,
	srcRootRef *block.BlockRef,
	cleanSrc string,
	roles []OutputRole,
	slots map[OutputRole]*roleTreeSlot,
	classify func(clean string) OutputRole,
	opts TarImportOptions,
	ts time.Time,
) error {
	// Open a read-only UnixFS handle over the sandbox output tree and tar reader.
	srcCs := cs.Clone()
	srcCs.SetRootRef(srcRootRef)
	rfs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, srcCs, nil)
	defer rfs.Release()
	srcHandle, err := unixfs.NewFSHandle(rfs)
	if err != nil {
		return err
	}
	defer srcHandle.Release()

	// Open the staged tar file inside the sandbox output tree for streaming.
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

	// Allocate one writable UnixFS tree per owned role and ensure cleanup on exit.
	defer func() {
		for _, role := range roles {
			slots[role].release()
		}
	}()
	for _, role := range roles {
		slot, serr := openRoleTreeSlot(ctx, cs)
		if serr != nil {
			return serr
		}
		slots[role] = slot
	}

	// Stream tar entries once, routing each entry strictly to its owning role slot.
	if err := streamTarIntoRoleSlots(ctx, tr, slots, classify, opts, ts); err != nil {
		return err
	}
	for _, role := range roles {
		slot := slots[role]
		slot.res.RootRef = slot.tree.GetRef().GetRootRef().CloneVT()
	}
	return nil
}

// streamTarIntoRoleSlots iterates tr once, enforcing path safety and entry
// limits across the entire archive while writing each entry only into its
// classified role slot when that role is owned.
func streamTarIntoRoleSlots(
	ctx context.Context,
	tr *tar.Reader,
	slots map[OutputRole]*roleTreeSlot,
	classify func(clean string) OutputRole,
	opts TarImportOptions,
	ts time.Time,
) error {
	// Enforce effective bounded limits across all entries in the staged archive.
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
		dest := classify(clean)
		slot, owned := slots[dest]
		if !owned {
			continue
		}
		pkgOwner := opts.DefaultPackage
		if mapped, ok := opts.PathPackageOwners[clean]; ok && mapped != "" {
			pkgOwner = mapped
		}
		if err := importSingleTarEntry(ctx, slot.rootHandle, tr, hdr, clean, pkgOwner, opts, limits, ts, slot.res, slot.driverSet, slot.firmwareSet); err != nil {
			return err
		}
	}
}
