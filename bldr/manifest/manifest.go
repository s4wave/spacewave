// Package bldr_manifest defines the Manifest, one revision of one plugin built
// for one platform, and the references used to select and fetch it.
//
// A Manifest holds its ManifestMeta, the entrypoint path inside the
// distribution filesystem, references to the distribution and asset UnixFS
// roots, and the sorted plugin IDs it depends on, which the host loads and holds
// while it runs. ManifestMeta carries the selection fields: manifest ID, build
// type, platform ID and revision, where a higher revision wins. It also carries
// the hints a host acts on before the plugin runs: whether it may run in the
// background once its user confirms, the Flowgraph node types it registers, and
// the World operation types it handles, so a replica that meets such an
// operation can start the plugin and wait for its handler.
//
// The Manifest declares no services, routes or object types. A plugin registers
// those after it starts, so the same Manifest shape serves a native binary, a
// WebAssembly worker, a GoScript module and a TypeScript module. A ManifestRef
// pairs ManifestMeta with the ObjectRef of the Manifest block, and a
// ManifestBundle groups references under one timestamp.
package bldr_manifest

import (
	"context"
	"io/fs"
	"strconv"
	"strings"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/go-git/go-billy/v6"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/net/util/labels"
)

// ValidateManifestID validates a manifest ID.
func ValidateManifestID(id string, allowEmpty bool) error {
	if id == "" {
		if allowEmpty {
			return nil
		}
		return ErrEmptyManifestID
	}
	if err := labels.ValidateDNSLabel(id); err != nil {
		return errors.Wrap(err, "manifest_id")
	}
	return nil
}

// validate validates the request.
func (f *FetchManifestRequest) validate() error {
	if err := f.ToDirective().Validate(); err != nil {
		return err
	}
	return nil
}

// NewManifest constructs a new Manifest.
func NewManifest(meta *ManifestMeta, entrypoint string) *Manifest {
	return &Manifest{
		Meta:       meta,
		Entrypoint: entrypoint,
	}
}

// NewManifestBlock constructs a new Manifest block.
func NewManifestBlock() block.Block {
	return &Manifest{}
}

// NewManifestArtifactKey identifies immutable content within a World. Bucket
// location is excluded so materializing the same DAG preserves its object key.
func NewManifestArtifactKey(ref *bucket.ObjectRef) string {
	return "bldr/manifest/" + ref.GetRootRef().GetHash().MarshalString()
}

// NewManifestKey builds a key for a manifest associated with another object.
func NewManifestKey(baseObjKey string, manifestMeta *ManifestMeta) string {
	// Default the build type to dev when unset.
	buildType := manifestMeta.GetBuildType()
	if buildType == "" {
		buildType = string(BuildType_DEV)
	}

	// Join the base key, manifest id, build type, rev, and optional platform.
	manifestKeyPts := []string{
		baseObjKey,
		"manifest",
		manifestMeta.GetManifestId(),
		buildType,
		strconv.FormatUint(manifestMeta.GetRev(), 10),
	}
	if platformID := manifestMeta.GetPlatformId(); platformID != "" {
		manifestKeyPts = append(manifestKeyPts, platformID)
	}
	return strings.Join(manifestKeyPts, "/")
}

// UnmarshalManifest unmarshals a Manifest block from the cursor.
func UnmarshalManifest(ctx context.Context, bcs *block.Cursor) (*Manifest, error) {
	return block.UnmarshalBlock[Manifest](ctx, bcs)
}

// ManifestTreeWriter populates a dist or assets UnixFS root at bcs.
type ManifestTreeWriter func(ctx context.Context, bcs *block.Cursor, ts *timestamp.Timestamp) error

// CreateManifestWithWriters writes the manifest at the block cursor using
// optional callbacks to populate its dist and assets UnixFS roots. A nil
// writer initializes that root as an empty directory, matching
// CreateManifestWithBilly.
func CreateManifestWithWriters(
	ctx context.Context,
	bcs *block.Cursor,
	manifest *Manifest,
	writeDist, writeAssets ManifestTreeWriter,
	ts *timestamp.Timestamp,
) error {
	// Attach the manifest block before populating its dist and assets roots.
	bcs.SetBlock(manifest, true)
	if writeDist != nil {
		if err := writeDist(ctx, bcs.FollowRef(3, nil), ts); err != nil {
			return err
		}
	} else if err := unixfs_block.CreateFromBillyFS(ctx, bcs.FollowRef(3, nil), nil, ts); err != nil {
		return err
	}
	if writeAssets != nil {
		return writeAssets(ctx, bcs.FollowRef(4, nil), ts)
	}
	return unixfs_block.CreateFromBillyFS(ctx, bcs.FollowRef(4, nil), nil, ts)
}

// CreateManifestWithBilly writes the manifest at the block cursor with billy
// filesystem instances for its dist and assets trees.
// Note: supports symlinks if the fs implements billy.Symlink.
// Note: nil fs will leave that portion of the manifest empty.
func CreateManifestWithBilly(
	ctx context.Context,
	bcs *block.Cursor,
	manifest *Manifest,
	distFs, assetsFs billy.Filesystem,
	ts *timestamp.Timestamp,
) error {
	bcs.SetBlock(manifest, true)
	if err := unixfs_block.CreateFromBillyFS(ctx, bcs.FollowRef(3, nil), distFs, ts); err != nil {
		return err
	}
	return unixfs_block.CreateFromBillyFS(ctx, bcs.FollowRef(4, nil), assetsFs, ts)
}

// CreateManifestWithIoFS writes the manifest at the block cursor with io/fs.FS
// instances for its dist and assets trees.
//
// Symlinks are not supported: https://github.com/golang/go/issues/49580.
func CreateManifestWithIoFS(
	ctx context.Context,
	bcs *block.Cursor,
	manifest *Manifest,
	distFs, assetsFs fs.FS,
	ts *timestamp.Timestamp,
) error {
	bcs.SetBlock(manifest, true)
	if err := unixfs_block.CreateFromFS(ctx, bcs.FollowRef(3, nil), distFs, ts); err != nil {
		return err
	}
	return unixfs_block.CreateFromFS(ctx, bcs.FollowRef(4, nil), assetsFs, ts)
}

// Validate validates the Manifest.
func (m *Manifest) Validate() error {
	// Validate the meta and the dist and assets filesystem refs.
	if err := m.GetMeta().Validate(false); err != nil {
		return errors.Wrap(err, "meta")
	}
	if err := m.GetDistFsRef().Validate(true); err != nil {
		return errors.Wrap(err, "dist_fs_ref")
	}
	if err := m.GetAssetsFsRef().Validate(true); err != nil {
		return errors.Wrap(err, "assets_fs_ref")
	}

	// The entrypoint must be set unless the manifest declares static web_pkgs
	// served directly from assets_fs_ref without executing a plugin worker.
	if m.GetEntrypoint() == "" && len(m.GetWebPkgs()) == 0 {
		return ErrEmptyEntrypoint
	}
	for i, dep := range m.GetDeps() {
		if err := ValidateManifestID(dep, false); err != nil {
			return errors.Wrapf(err, "deps[%d]", i)
		}
	}
	return nil
}

// ApplyBlockRef applies a ref change with a field id.
// The reference may be nil if the child block is nil.
func (m *Manifest) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	switch id {
	case 3:
		m.DistFsRef = ptr
	case 4:
		m.AssetsFsRef = ptr
	}
	return nil
}

// GetBlockRefs returns all block references by ID.
// May return nil, and values may also be nil.
// The returned map does not include pending references (in a cursor).
func (m *Manifest) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	n := make(map[uint32]*block.BlockRef)
	n[3] = m.GetDistFsRef()
	n[4] = m.GetAssetsFsRef()
	return n, nil
}

// FollowAssetsFsRef follows the AssetsFsRef.
func (m *Manifest) FollowAssetsFsRef(bcs *block.Cursor) *block.Cursor {
	return bcs.FollowRef(4, m.GetAssetsFsRef())
}

// GetBlockRefCtor returns the constructor for the block at the ref id.
// Return nil to indicate invalid ref ID or unknown.
func (m *Manifest) GetBlockRefCtor(id uint32) block.Ctor {
	switch id {
	case 3:
		return unixfs_block.NewFSNodeBlock
	case 4:
		return unixfs_block.NewFSNodeBlock
	}
	return nil
}

// _ is a type assertion
var (
	_ block.Block         = (*Manifest)(nil)
	_ block.BlockWithRefs = (*Manifest)(nil)
)
