package git_world

import (
	"context"
	"time"

	"github.com/go-git/go-git/v6"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	git_block "github.com/s4wave/spacewave/db/git/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_scratch "github.com/s4wave/spacewave/db/unixfs/scratch"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// NewGitWorktreeCheckoutOp constructs a new GitWorktreeCheckoutOp block. The
// checked-out files take the time ts.
func NewGitWorktreeCheckoutOp(
	objKey string,
	repoObjKey string,
	checkoutOpts *git_block.CheckoutOpts,
	ts time.Time,
) *GitWorktreeCheckoutOp {
	return &GitWorktreeCheckoutOp{
		ObjectKey:     objKey,
		RepoObjectKey: repoObjKey,
		CheckoutOpts:  checkoutOpts,
		Timestamp:     unixfs_block.ToTimestamp(ts, false),
	}
}

// Validate checks the create worktree operation.
func (o *GitWorktreeCheckoutOp) Validate() error {
	if o.GetObjectKey() == "" {
		return world.ErrEmptyObjectKey
	}
	if err := o.GetCheckoutOpts().Validate(); err != nil {
		return errors.Wrap(err, "checkout_opts")
	}
	return nil
}

// ApplyWorldOp applies the operation as a world operation.
func (o *GitWorktreeCheckoutOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	worldHandle world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Require the worktree and repository object identifiers for checkout.
	objKey := o.GetObjectKey()
	repoObjKey := o.GetRepoObjectKey()
	if objKey == "" || repoObjKey == "" {
		return false, world.NewOpRefusedError(world.ErrEmptyObjectKey)
	}

	// call git to checkout to the repo
	ts := o.GetTimestamp().AsTime()
	checkoutOpts, err := o.GetCheckoutOpts().BuildCheckoutOpts()
	if err != nil {
		return false, err
	}

	// Open the referenced UnixFS workdir for checkout materialization.
	workdirRef, err := WorktreeLookupWorkdirRef(ctx, worldHandle, objKey)
	if err != nil {
		return false, err
	}
	wdFsHandle, err := unixfs_world.BuildFSFromUnixfsRef(
		ctx,
		le,
		worldHandle,
		sender,
		workdirRef,
		true,
		false,
		ts,
	)
	if err != nil {
		return false, err
	}
	defer wdFsHandle.Release()

	// Arrange cleanup of the scratch checkout.
	var scratch *unixfs_scratch.FS
	defer func() {
		if scratch != nil {
			scratch.Release()
		}
	}()

	// Check out the repository and persist the worktree index.
	_, _, err = AccessWorldObjectWorktree(
		ctx,
		worldHandle,
		objKey,
		true,
		nil,
		func(bcs *block.Cursor, worktree *Worktree) error {
			// Open the worktree's HEAD reference store before materializing checkout.
			bcs.SetBlock(worktree, true)
			hrs, err := worktree.FollowHeadRefStore(bcs)
			if err != nil {
				return err
			}

			// Materialize the repository checkout and capture its index.
			scratch, err = checkoutToScratch(
				ctx,
				worldHandle,
				repoObjKey,
				true,
				worktree,
				hrs,
				wdFsHandle,
				ts,
				func(repo *git.Repository) error {
					// Go-git stores the new index in the worktree itself.
					return checkoutRepoWorktree(repo, checkoutOpts)
				},
			)
			return err
		},
	)
	if err != nil {
		return unixfs_scratch.IsStorageError(err), err
	}

	// Synchronize the checked-out files into the UnixFS workdir.
	if err := syncScratchToUnixfsRefBatch(
		ctx,
		worldHandle,
		workdirRef,
		sender,
		ts,
		scratch,
	); err != nil {
		return unixfs_scratch.IsStorageError(err), err
	}
	return false, nil
}

// _ is a type assertion
var _ world.Operation = (*GitWorktreeCheckoutOp)(nil)
