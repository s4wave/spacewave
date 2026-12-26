package git_world

import (
	"context"
	"os"
	"time"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/pkg/errors"
	git_block "github.com/s4wave/spacewave/db/git/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	unixfs_scratch "github.com/s4wave/spacewave/db/unixfs/scratch"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// checkoutToScratch seeds a scratch filesystem from the current UnixFS workdir,
// if there is one, and runs the Git callback on it. It returns the scratch
// filesystem for the import, which the caller releases.
//
// Every device that replays the operation stores what the callback leaves there
// and in the index, so writes take the operation's time ts.
func checkoutToScratch(
	ctx context.Context,
	ws world.WorldState,
	repoObjKey string,
	updateWorld bool,
	indexStore storer.IndexStorer,
	refStore git_block.ReferenceStore,
	seedHandle *unixfs.FSHandle,
	ts time.Time,
	cb func(repo *git.Repository) error,
) (_ *unixfs_scratch.FS, err error) {
	// Seed the scratch filesystem from the existing World workdir.
	scratch, err := unixfs_scratch.New(ts)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			scratch.Release()
		}
	}()
	if seedHandle != nil {
		if err := unixfs_sync.SyncToScratch(ctx, scratch, seedHandle); err != nil {
			return nil, err
		}
	}

	// Apply the Git operation against the scratch files and World stores.
	if _, _, err := AccessWorldObjectRepo(
		ctx,
		ws,
		repoObjKey,
		updateWorld,
		indexStore,
		scratch,
		refStore,
		cb,
	); err != nil {
		return nil, err
	}
	return scratch, nil
}

// syncScratchToUnixfsRefBatch resets the target UnixFS object, then imports the
// scratch filesystem through the batch writer so the resulting workdir tree is
// written in one logical commit.
func syncScratchToUnixfsRefBatch(
	ctx context.Context,
	ws world.WorldState,
	workdirRef *unixfs_world.UnixfsRef,
	sender peer.ID,
	ts time.Time,
	scratch *unixfs_scratch.FS,
) error {
	// Reset the root workdir before importing its replacement tree.
	if len(workdirRef.GetPath().GetNodes()) != 0 {
		return world.NewOpRefusedError(errors.New("batch worktree sync does not support non-root workdir paths"))
	}
	_, _, err := unixfs_world.FsInit(
		ctx,
		ws,
		sender,
		workdirRef.GetObjectKey(),
		workdirRef.GetFsType(),
		nil,
		true,
		ts,
	)
	if err != nil {
		return err
	}

	// Retain a source handle until the batch writer finishes importing.
	srcCursor, err := unixfs_iofs.NewLinkFSCursor(scratch.ReadLinkFS())
	if err != nil {
		return err
	}
	srcHandle, err := unixfs.NewFSHandle(srcCursor)
	if err != nil {
		srcCursor.Release()
		return err
	}
	defer srcHandle.Release()

	// Commit the replacement filesystem through the World batch writer.
	b := unixfs_world.NewBatchFSWriter(
		ws,
		workdirRef.GetObjectKey(),
		workdirRef.GetFsType(),
		sender,
	)
	defer b.Release()
	return unixfs_sync.SyncToUnixfsBatch(ctx, b, srcHandle, nil)
}

// checkoutRepoWorktree uses go-git's checkout contract to update HEAD and the
// worktree together. A sentinel prevents pruning the temporary worktree root.
// Options that name no branch or commit check out the repository's HEAD, or
// master if HEAD names a branch without commits.
func checkoutRepoWorktree(repo *git.Repository, opts *git.CheckoutOptions) (err error) {
	// Name HEAD's branch, since go-git takes empty options to mean master.
	if opts.Branch == "" && opts.Hash.IsZero() {
		head, err := repo.Storer.Reference(plumbing.HEAD)
		if err != nil {
			return err
		}
		atHead := *opts
		if head.Type() == plumbing.SymbolicReference {
			_, err = repo.Storer.Reference(head.Target())
			atHead.Branch = head.Target()
		} else {
			atHead.Hash = head.Hash()
		}
		if err != nil && !errors.Is(err, plumbing.ErrReferenceNotFound) {
			return err
		}
		if err == nil {
			opts = &atHead
		}
	}

	// Reject platform-dependent or unsafe paths before go-git writes any file.
	if err := validateCheckoutTree(repo, opts); err != nil {
		return err
	}

	// Open the worktree before reserving a file in its filesystem.
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}

	// Keep the temporary root non-empty while a forced checkout deletes files.
	if opts.Force {
		worktreeFS := wt.Filesystem()
		sentinel, err := worktreeFS.TempFile(".", ".spacewave-checkout-sentinel-")
		if err != nil {
			return err
		}
		defer func() {
			if removeErr := worktreeFS.Remove(sentinel.Name()); removeErr != nil && !os.IsNotExist(removeErr) && err == nil {
				err = removeErr
			}
		}()
		if err := sentinel.Close(); err != nil {
			return err
		}
	}

	// Checkout retains the previous tree for deletions and sets a detached HEAD
	// for a hash target without moving the original branch.
	return wt.Checkout(opts)
}
