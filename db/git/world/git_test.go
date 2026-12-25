package git_world

import (
	"io"
	"testing"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-git/v6"
	git_block "github.com/s4wave/spacewave/db/git/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
)

// TestGitClone checks that a clone with a worktree, and a second worktree
// created from it, each hold the files of HEAD.
func TestGitClone(t *testing.T) {
	// Start a World and create a source repository.
	ctx, le, ws, cleanup, sender := newGitWorldState(t)
	defer cleanup()
	repoDir, _, _ := createSourceRepo(t)
	repoKey := "repo/test"
	opTs := unixfs_block.FillPlaceholderTimestamp(nil)
	checkout := &git_block.CheckoutOpts{Force: true}
	workdirRef := func(key string) *unixfs_world.UnixfsRef {
		return &unixfs_world.UnixfsRef{ObjectKey: key, FsType: unixfs_world.FSType_FSType_FS_NODE}
	}

	// Clone it with a worktree.
	first := NewGitCreateWorktreeOp("first", repoKey, workdirRef("first/workdir"), true, checkout, false, opTs.AsTime())
	if _, err := GitClone(ctx, ws, repoKey, sender, &git_block.CloneOpts{Url: repoDir}, nil, io.Discard, first, opTs); err != nil {
		t.Fatal(err)
	}

	// Create a second worktree.
	if err := GitCreateWorktree(ctx, ws, sender, "second", repoKey, workdirRef("second/workdir"), true, checkout, false, opTs.AsTime()); err != nil {
		t.Fatal(err)
	}

	// Each worktree holds HEAD's only file, unmodified.
	for _, key := range []string{"first", "second"} {
		err := AccessWorldObjectRepoWithWorktree(ctx, le, ws, repoKey, key, opTs.AsTime(), false, sender, func(repo *git.Repository, workDir billy.Filesystem) error {
			if _, err := workDir.Stat("dir/two.txt"); err != nil {
				return err
			}
			wt, err := repo.Worktree()
			if err != nil {
				return err
			}
			status, err := wt.Status()
			if err != nil {
				return err
			}
			if !status.IsClean() {
				t.Errorf("worktree %s is not clean:\n%s", key, status)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("worktree %s: %v", key, err)
		}
	}
}
