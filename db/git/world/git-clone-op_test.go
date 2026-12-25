package git_world

import (
	"testing"

	"github.com/go-git/go-git/v6"
	git_block "github.com/s4wave/spacewave/db/git/block"
)

// TestGitCloneOp checks that the clone and fetch operations store a repository
// whose HEAD is the source's.
func TestGitCloneOp(t *testing.T) {
	// Start a World and create a source repository.
	ctx, _, ws, cleanup, sender := newGitWorldState(t)
	defer cleanup()
	repoDir, _, headHash := createSourceRepo(t)

	// Clone it without a worktree.
	repoKey := "repo/test"
	cloneOp := &GitCloneOp{
		ObjectKey:       repoKey,
		CloneOpts:       &git_block.CloneOpts{Url: repoDir, DisableCheckout: true},
		DisableCheckout: true,
	}
	if _, _, err := ws.ApplyWorldOp(ctx, cloneOp, sender); err != nil {
		t.Fatal(err)
	}

	// Fetch into the clone, which already has every commit.
	fetchOp := NewGitFetchOp(repoKey, &git_block.FetchOpts{RemoteUrl: repoDir})
	if _, _, err := ws.ApplyWorldOp(ctx, fetchOp, sender); err != nil {
		t.Fatal(err)
	}

	// The stored HEAD is the source's.
	_, _, err := AccessWorldObjectRepo(ctx, ws, repoKey, false, nil, nil, nil, func(repo *git.Repository) error {
		head, err := repo.Head()
		if err != nil {
			return err
		}
		if head.Hash() != headHash {
			t.Fatalf("HEAD is %s, want %s", head.Hash(), headHash)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
