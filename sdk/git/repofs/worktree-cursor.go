package repofs

import (
	"context"
	"slices"

	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/index"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	git_unixfs "github.com/s4wave/spacewave/db/git/unixfs"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/world"
)

// NewWorktreeFSCursor builds a cursor over the .git directory of a git/worktree
// object for a long-lived mount: it opens a new snapshot whenever the
// repository or the worktree has changed. ctx must outlive the cursor.
func NewWorktreeFSCursor(ctx context.Context, ws world.WorldState, objectKey string) unixfs.FSCursor {
	return unixfs.NewFSCursorGetter(func(context.Context) (unixfs.FSCursor, error) {
		return OpenWorktreeFSCursor(ctx, ws, objectKey)
	})
}

// OpenWorktreeFSCursor opens a read-only cursor over the .git directory of a
// git/worktree object. It combines the linked repository with the HEAD and
// index of the worktree, so Git treats the directory next to it as a regular
// checkout. The cursor releases itself when the repository or the worktree
// changes. ctx must outlive the cursor.
func OpenWorktreeFSCursor(ctx context.Context, ws world.WorldState, objectKey string) (_ unixfs.FSCursor, err error) {
	// Release everything acquired so far when a later step fails.
	var rels []func()
	release := func() {
		for _, rel := range slices.Backward(rels) {
			rel()
		}
	}
	defer func() {
		if err != nil {
			release()
		}
	}()

	// Watch the worktree from the root its HEAD and index are read at.
	worktreeObj, err := world.MustGetObject(ctx, ws, objectKey)
	if err != nil {
		return nil, errors.Wrap(err, "worktree")
	}
	rels = append(rels, func() { world.ReleaseObjectState(worktreeObj) })
	root, rev, err := worktreeObj.GetRootRef(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "worktree")
	}
	worktreeWatch := newObjectWatch(ctx, ws, worktreeObj)
	worktreeWatch.setBase(root, rev)
	rels = append(rels, worktreeWatch.close)

	// Read the worktree before the repository. A commit publishes its objects
	// to the repository first, so the repository snapshot then holds every
	// object that HEAD and the index name.
	repoKey, err := git_world.WorktreeLookupRepoKey(ctx, ws, objectKey)
	if err != nil {
		return nil, err
	}
	worktree, err := readDotGitWorktree(ctx, ws, objectKey)
	if err != nil {
		return nil, errors.Wrap(err, "worktree")
	}

	// Open the repository snapshot.
	repoObj, err := world.MustGetObject(ctx, ws, repoKey)
	if err != nil {
		return nil, errors.Wrap(err, "repository")
	}
	rels = append(rels, func() { world.ReleaseObjectState(repoObj) })
	eng := NewEngine(ctx, ws, repoObj)
	rels = append(rels, eng.Close)
	tx, err := eng.NewTransaction(ctx, false)
	if err != nil {
		return nil, errors.Wrap(err, "repository")
	}
	rels = append(rels, tx.Discard)

	// The cursor observes both objects and owns their resources.
	return git_unixfs.NewDotGitFSCursorWithOptions(
		tx,
		"",
		git_unixfs.WithDotGitWorktree(worktree),
		git_unixfs.WithDotGitChangeSource(changeSources{eng, worktreeWatch}),
		git_unixfs.WithDotGitReleaseFn(release),
	), nil
}

// readDotGitWorktree reads the HEAD and index of the worktree objectKey.
func readDotGitWorktree(ctx context.Context, ws world.WorldState, objectKey string) (*git_unixfs.DotGitWorktree, error) {
	// Read both from one revision of the worktree.
	var head *plumbing.Reference
	var idx *index.Index
	_, _, err := git_world.AccessWorldObjectWorktree(ctx, ws, objectKey, false, nil, func(bcs *block.Cursor, wt *git_world.Worktree) error {
		// Read the checked-out branch or commit.
		hrs, err := wt.FollowHeadRefStore(bcs)
		if err != nil {
			return err
		}
		head, err = hrs.GetReference(plumbing.HEAD)
		if err != nil && !errors.Is(err, plumbing.ErrReferenceNotFound) {
			return err
		}

		// Read the index.
		idx, err = wt.Index()
		return err
	})
	if err != nil {
		return nil, err
	}
	return git_unixfs.NewDotGitWorktree(objectKey, head, idx)
}
