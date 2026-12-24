package git_world

import (
	"context"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// LookupWorktreeHead returns the checked-out reference of the worktree object
// at worktreeKey, resolved to a commit in the repository object at repoKey.
// The reference is named by the checked-out branch, or HEAD when detached.
// Returns nil when the worktree has no commit checked out.
func LookupWorktreeHead(ctx context.Context, ws world.WorldState, worktreeKey, repoKey string) (*plumbing.Reference, error) {
	// Read HEAD from the worktree's ref store.
	head, err := ReadWorktreeHead(ctx, ws, worktreeKey)
	if err != nil || head == nil {
		return nil, err
	}

	// Resolve a branch HEAD to its commit in the repository.
	if head.Type() == plumbing.SymbolicReference {
		branch := head.Target()
		head = nil
		_, _, err = AccessWorldObjectRepo(ctx, ws, repoKey, false, nil, nil, nil, func(repo *git.Repository) error {
			// Resolve the branch when the repository has it.
			ref, err := repo.Reference(branch, true)
			if errors.Is(err, plumbing.ErrReferenceNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			head = plumbing.NewHashReference(branch, ref.Hash())
			return nil
		})
		if err != nil || head == nil {
			return nil, err
		}
	}

	// Treat a zero hash as no checked-out commit.
	if head.Hash() == plumbing.ZeroHash {
		return nil, nil
	}
	return head, nil
}

// LookupWorktreeBranch returns the full name of the branch the worktree object
// at worktreeKey has checked out, which may have no commits. It is empty when
// HEAD is detached.
func LookupWorktreeBranch(ctx context.Context, ws world.WorldState, worktreeKey, repoKey string) (plumbing.ReferenceName, error) {
	// Read HEAD from the worktree, or from the repository it shares it with.
	head, err := ReadWorktreeHead(ctx, ws, worktreeKey)
	if err != nil {
		return "", err
	}
	if head == nil {
		_, _, err := AccessWorldObjectRepo(ctx, ws, repoKey, false, nil, nil, nil, func(repo *git.Repository) error {
			var err error
			head, err = repo.Reference(plumbing.HEAD, false)
			return err
		})
		if err != nil {
			return "", err
		}
	}

	// Only a symbolic HEAD names a branch.
	if head.Type() != plumbing.SymbolicReference {
		return "", nil
	}
	return head.Target(), nil
}

// ReadWorktreeHead returns the HEAD stored in the worktree object at
// worktreeKey: a symbolic reference to a branch, which may have no commits, or
// a hash reference when detached. It returns nil when the worktree stores no
// HEAD and so uses that of its repository.
func ReadWorktreeHead(ctx context.Context, ws world.WorldState, worktreeKey string) (*plumbing.Reference, error) {
	var head *plumbing.Reference
	_, _, err := AccessWorldObjectWorktree(ctx, ws, worktreeKey, false, nil, func(bcs *block.Cursor, wt *Worktree) error {
		// Follow the ref store and read HEAD when it is set.
		hrs, err := wt.FollowHeadRefStore(bcs)
		if err != nil {
			return err
		}
		head, err = hrs.GetReference(plumbing.HEAD)
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			return nil
		}
		return err
	})
	return head, err
}
