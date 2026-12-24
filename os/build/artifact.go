package os_build

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/s4wave/spacewave/db/world"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// imageHeaderInspectBytes is the prefix size read when validating binary image
// magic headers (covers ELF, Linux bzImage HdrS, tar ustar, and ext2/4 superblock).
const imageHeaderInspectBytes = 2048

// TreeManifest summarizes a verified, read-back UnixFS output tree.
type TreeManifest struct {
	// Name is the declared output tree name (for example, "images").
	Name string
	// RootRef is the marshaled UnixFS root BlockRef string.
	RootRef string
	// EntryCount is the number of non-directory entries verified readable.
	EntryCount int
	// TotalBytes is the sum of all verified file sizes in bytes.
	TotalBytes int64
	// Digest is the deterministic SHA-256 hex digest over all sorted entries.
	Digest string
	// Entries lists every verified file or symlink sorted by Path.
	Entries []ArtifactEntry
}

// FindEntry returns the verified entry at relPath if present.
func (m *TreeManifest) FindEntry(relPath string) (ArtifactEntry, bool) {
	if m == nil {
		return ArtifactEntry{}, false
	}
	idx, ok := slices.BinarySearchFunc(m.Entries, relPath, func(e ArtifactEntry, target string) int {
		return cmp.Compare(e.Path, target)
	})
	if !ok {
		return ArtifactEntry{}, false
	}
	return m.Entries[idx], true
}

// InspectUnixFSTree opens rootRef in ws, streams every file in the tree to
// confirm readability and SHA-256 digests, and returns its TreeManifest.
func InspectUnixFSTree(
	ctx context.Context,
	ws world.WorldState,
	name string,
	rootRef *block.BlockRef,
) (*TreeManifest, error) {
	return inspectUnixFSTree(ctx, ws, name, rootRef, symlinkPolicyForArtifact(name))
}

// InspectHandoffTree inspects a system-source handoff tree as InspectUnixFSTree
// does, but accepts every symlink and reports its target as stored, since a
// distribution's root filesystem may hold links that promotion would refuse.
func InspectHandoffTree(
	ctx context.Context,
	ws world.WorldState,
	name string,
	rootRef *block.BlockRef,
) (*TreeManifest, error) {
	return inspectUnixFSTree(ctx, ws, name, rootRef, symlinkPolicyAsStored)
}

// inspectUnixFSTree reads and hashes the tree at rootRef, applying policy to its
// symlinks.
func inspectUnixFSTree(
	ctx context.Context,
	ws world.WorldState,
	name string,
	rootRef *block.BlockRef,
	policy symlinkPolicy,
) (*TreeManifest, error) {
	// Require a valid WorldState and non-empty root BlockRef.
	if ws == nil {
		return nil, errors.Wrap(ErrOutputUnreadable, "world state is nil")
	}
	if rootRef == nil || rootRef.GetEmpty() {
		return nil, errors.Wrapf(ErrOutputUnreadable, "output %q has empty root ref", name)
	}

	// Walk and hash every entry under rootRef inside a single storage read scope.
	var entries []ArtifactEntry
	var totalBytes int64
	err := ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Start over on a replay.
		entries, totalBytes = nil, 0

		// Open a read-only UnixFS directory cursor at rootRef.
		treeCs := cs.Clone()
		treeCs.SetRootRef(rootRef)
		treeFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer treeFS.Release()
		handle, err := unixfs.NewFSHandle(treeFS)
		if err != nil {
			return err
		}
		defer handle.Release()
		return walkVerifyTree(ctx, handle, "", policy, &entries, &totalBytes)
	})
	if err != nil {
		if errors.Is(err, ErrSymlinkEscape) || errors.Is(err, ErrUnsupportedEntry) {
			return nil, errors.Wrapf(err, "read output tree %q", name)
		}
		return nil, errors.Wrapf(ErrOutputUnreadable, "read output tree %q: %v", name, err)
	}

	// Sort entries deterministically and compute the overall manifest digest.
	slices.SortFunc(entries, func(a, b ArtifactEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})
	h := sha256.New()
	for _, e := range entries {
		_, _ = h.Write([]byte(
			e.Path + "\x00" +
				strconv.FormatInt(e.Size, 10) + "\x00" +
				strconv.FormatUint(uint64(e.Mode), 8) + "\x00" +
				e.SHA256 + "\x00" +
				e.SymlinkTarget + "\x00",
		))
	}
	return &TreeManifest{
		Name:       name,
		RootRef:    rootRef.MarshalString(),
		EntryCount: len(entries),
		TotalBytes: totalBytes,
		Digest:     hex.EncodeToString(h.Sum(nil)),
		Entries:    entries,
	}, nil
}

// VerifyRequiredOutputs checks that every required path exists in manifest.
func VerifyRequiredOutputs(manifest *TreeManifest, requiredPaths []string) error {
	// Require a verified manifest before checking required artifact paths.
	if manifest == nil {
		return errors.Wrap(ErrOutputIncomplete, "manifest is nil")
	}
	var missing []string
	for _, rel := range requiredPaths {
		if _, ok := manifest.FindEntry(rel); !ok {
			missing = append(missing, rel)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return errors.Wrapf(ErrOutputIncomplete, "missing required artifacts in %q: %v", manifest.Name, missing)
	}
	return nil
}

// VerifyImageRequirements opens each declared image path in the UnixFS tree at
// rootRef, reads its leading header bytes, and enforces its binary format and
// minimum byte size. Missing or fake stub files fail closed with ErrInvalidArtifact.
func VerifyImageRequirements(
	ctx context.Context,
	ws world.WorldState,
	treeName string,
	rootRef *block.BlockRef,
	requirements []ImageRequirement,
) error {
	// Skip when no binary image requirements were declared.
	if len(requirements) == 0 {
		return nil
	}
	if ws == nil || rootRef == nil || rootRef.GetEmpty() {
		return errors.Wrapf(ErrOutputUnreadable, "cannot verify image headers in %q: missing root ref", treeName)
	}

	// Read each required file's size and leading bytes inside one storage scope.
	return ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open the read-only UnixFS filesystem at rootRef.
		treeCs := cs.Clone()
		treeCs.SetRootRef(rootRef)
		treeFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer treeFS.Release()
		handle, err := unixfs.NewFSHandle(treeFS)
		if err != nil {
			return errors.Wrapf(ErrOutputUnreadable, "open tree %q: %v", treeName, err)
		}
		defer handle.Release()

		// Check every declared image path for existence, size, and binary header magic.
		iofs := unixfs_iofs.NewFS(ctx, handle)
		for _, req := range requirements {
			f, err := iofs.Open(req.Path)
			if err != nil {
				return errors.Wrapf(ErrOutputIncomplete, "missing required image %q in %q: %v", req.Path, treeName, err)
			}
			stat, statErr := f.Stat()
			if statErr != nil {
				_ = f.Close()
				return errors.Wrapf(ErrOutputUnreadable, "stat image %q: %v", req.Path, statErr)
			}
			header := make([]byte, imageHeaderInspectBytes)
			n, readErr := io.ReadFull(f, header)
			_ = f.Close()
			if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
				return errors.Wrapf(ErrOutputUnreadable, "read header of %q: %v", req.Path, readErr)
			}
			if err := req.ValidateHeader(stat.Size(), header[:n]); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReadBlockOutput fetches the raw bytes of a scalar Forge output block (such as
// show-info.json) from ws.
func ReadBlockOutput(ctx context.Context, ws world.WorldState, ref *block.BlockRef) ([]byte, error) {
	// Require a valid WorldState and non-empty block reference.
	if ws == nil || ref == nil || ref.GetEmpty() {
		return nil, errors.Wrap(ErrOutputUnreadable, "missing scalar output block ref")
	}
	var out []byte
	err := ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Fetch the stored block bytes and fail closed if the block is absent.
		data, exists, getErr := cs.GetBlock(ctx, ref)
		if getErr != nil {
			return getErr
		}
		if !exists {
			return errors.Wrap(ErrOutputUnreadable, "block not found")
		}
		out = slices.Clone(data)
		return nil
	})
	if err != nil {
		return nil, errors.Wrapf(ErrOutputUnreadable, "read scalar block %s: %v", ref.MarshalString(), err)
	}
	return out, nil
}

// ValidateRealShowInfo parses raw Buildroot make show-info JSON with pins and
// rejects synthetic stub payloads lacking real Buildroot package metadata.
func ValidateRealShowInfo(raw []byte, pins *os_build_showinfo.BuildPins) (*os_build_showinfo.PackageGraph, error) {
	// Parse and validate DAG structure, unresolved edges, and cycles.
	if len(raw) == 0 {
		return nil, errors.Wrap(ErrInvalidShowInfo, "show-info.json is empty")
	}
	graph, err := os_build_showinfo.ParseShowInfo(raw, pins)
	if err != nil {
		return nil, errors.Wrapf(ErrInvalidShowInfo, "parse show-info.json: %v", err)
	}

	// Reject synthetic stubs that omit Buildroot's real package directory and
	// build/stamp directory fields.
	for _, name := range graph.Order {
		node := graph.Nodes[name]
		switch node.Type {
		case "target", "host", "rootfs":
		default:
			return nil, errors.Wrapf(ErrInvalidShowInfo, "package %q has invalid Buildroot type %q", name, node.Type)
		}
		if node.Type == "rootfs" || node.Virtual {
			continue
		}
		if strings.TrimSpace(node.PackageDir) == "" {
			return nil, errors.Wrapf(ErrInvalidShowInfo, "package %q missing real Buildroot package_dir", name)
		}
		if strings.TrimSpace(node.StampDir) == "" && strings.TrimSpace(node.BuildDir) == "" && strings.TrimSpace(node.SourceDir) == "" {
			return nil, errors.Wrapf(ErrInvalidShowInfo, "package %q missing real Buildroot build/stamp/source directory", name)
		}
	}
	return graph, nil
}

// StoreDirAsUnixFS imports a host directory into engine under objKey as an
// immutable UnixFS tree and returns its stored root BlockRef. Safe relative
// symlinks are preserved; escaping symlinks and unsupported entry types fail
// closed.
func StoreDirAsUnixFS(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	dir string,
	ts time.Time,
) (*block.BlockRef, error) {
	// Confirm dir exists as a directory before opening a confined os.Root over it.
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.Errorf("%s is not a directory", dir)
	}

	// Stream the confined directory tree into engine without following symlinks.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return StoreFSAsWorldObject(ctx, engine, objKey, root.FS(), ts)
}

// StoreBytesMapAsUnixFS stores a deterministic in-memory file map into engine
// under objKey as a UnixFS tree and returns its stored root BlockRef.
func StoreBytesMapAsUnixFS(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	files map[string][]byte,
	ts time.Time,
) (*block.BlockRef, error) {
	// Populate a MapFS with deterministic timestamps and 0644 permissions.
	mfs := make(fstest.MapFS, len(files))
	for p, data := range files {
		mfs[p] = &fstest.MapFile{
			Data:    data,
			Mode:    0o644,
			ModTime: ts,
		}
	}
	return StoreFSAsWorldObject(ctx, engine, objKey, mfs, ts)
}

// walkVerifyTree recursively streams every entry beneath dir into out.
func walkVerifyTree(
	ctx context.Context,
	dir *unixfs.FSHandle,
	prefix string,
	policy symlinkPolicy,
	out *[]ArtifactEntry,
	totalBytes *int64,
) error {
	// Read all directory entries before recursing into subdirectories.
	var dirents []unixfs.FSCursorDirent
	if err := dir.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		dirents = append(dirents, ent)
		return nil
	}); err != nil {
		return err
	}
	for _, ent := range dirents {
		name := ent.GetName()
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		if ent.GetIsDirectory() {
			child, err := dir.Lookup(ctx, name)
			if err != nil {
				return err
			}
			err = walkVerifyTree(ctx, child, rel, policy, out, totalBytes)
			child.Release()
			if err != nil {
				return err
			}
			continue
		}
		if ent.GetIsSymlink() {
			child, err := dir.Lookup(ctx, name)
			if err != nil {
				return err
			}
			parts, isAbs, targetErr := child.Readlink(ctx, "")
			child.Release()
			if targetErr != nil {
				return targetErr
			}
			nodes, outAbs, _, validErr := validateSymlinkPartsWithPolicy(rel, parts, isAbs, policy)
			if validErr != nil {
				return validErr
			}
			*out = append(*out, ArtifactEntry{
				Path:          rel,
				Mode:          fs.ModeSymlink | 0o777,
				SymlinkTarget: formatValidatedSymlinkTarget(nodes, outAbs),
			})
			continue
		}
		if ent.GetIsFile() {
			f, err := unixfs_iofs.NewFS(ctx, dir).Open(name)
			if err != nil {
				return err
			}
			stat, statErr := f.Stat()
			if statErr != nil {
				_ = f.Close()
				return statErr
			}
			h := sha256.New()
			n, copyErr := io.Copy(h, f)
			_ = f.Close()
			if copyErr != nil {
				return copyErr
			}
			*totalBytes += n
			*out = append(*out, ArtifactEntry{
				Path:   rel,
				Size:   n,
				Mode:   stat.Mode(),
				SHA256: hex.EncodeToString(h.Sum(nil)),
			})
			continue
		}
		return errors.Wrapf(ErrUnsupportedEntry, "unsupported unixfs entry %q", rel)
	}
	return nil
}
