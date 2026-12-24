//go:build !tinygo

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/pkg/errors"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_image "github.com/s4wave/spacewave/os/image"
	os_release "github.com/s4wave/spacewave/os/release"
)

// releaseRoot serves the UnixFS tree of one signed image and holds the storage
// it reads until released.
type releaseRoot struct {
	*unixfs_block_fs.FS
	// storage keeps the World's bucket open, which the tree's cursor shares.
	storage *bucket_lookup.Cursor
}

// Release releases the tree, then the storage under it.
func (r *releaseRoot) Release() {
	r.FS.Release()
	r.storage.Release()
}

// checkDirectory reads the root and returns an error unless it is a directory.
func (r *releaseRoot) checkDirectory(ctx context.Context) error {
	// Open the root node, which the tree serves through a cursor of its own.
	node, err := r.GetProxyCursor(ctx)
	if err != nil {
		return err
	}
	ops, err := node.GetCursorOps(ctx)
	if err != nil {
		return err
	}

	// Refuse a file or a link.
	if !ops.GetIsDirectory() {
		return errors.New("not a directory")
	}
	return nil
}

// openReleaseRoot opens the image that the os/release object key authorizes. It
// refuses any image that no approved signer signed: anyone who can write to the
// Space can replace the object, so only the signature says what may run. The root
// stays on this image when the release later moves to another. Opening reads the
// object and the image's root block, so an image the Space lacks fails here.
func (r *MountResolver) openReleaseRoot(ctx context.Context, key string) (unixfs.FSCursor, error) {
	// Require a signer before reading what it would have to authorize.
	signers := r.currentImageSigners()
	if len(signers) == 0 {
		return nil, errors.Wrap(forge_sandbox.ErrPolicyDenied, "this Device approves no image signer for the Space")
	}

	// Read the release and verify its authorization.
	release, err := os_release.ReadRelease(ctx, r.ws, key)
	if err != nil {
		return nil, err
	}
	image, signer, err := os_image.VerifyImage(release.GetAuthorization(), signers)
	if errors.Is(err, os_image.ErrSignerNotPinned) {
		return nil, errors.Wrap(forge_sandbox.ErrPolicyDenied, err.Error())
	}
	if err != nil {
		return nil, err
	}

	// Open the image's tree in the World's storage, through the signed transform.
	storage, err := r.ws.BuildStorageCursor(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "open world storage")
	}
	cursor, err := storage.FollowRef(ctx, image)
	if err != nil {
		storage.Release()
		return nil, errors.Wrap(err, "open image")
	}
	root := &releaseRoot{
		FS:      unixfs_block_fs.NewFS(context.WithoutCancel(ctx), unixfs_block.NodeType_NodeType_DIRECTORY, cursor, nil),
		storage: storage,
	}

	// Read the root directory, so that a missing image fails before the start.
	if err := root.checkDirectory(ctx); err != nil {
		root.Release()
		return nil, errors.Wrapf(err, "read image root %s", image.GetRootRef().MarshalString())
	}
	r.le.WithField("release", key).
		WithField("image", image.GetRootRef().MarshalString()).
		WithField("signer", signer.String()).
		Info("opened signed release as a sandbox root")
	return root, nil
}
