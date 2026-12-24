// Package git_testbed builds a World holding a Git repository with a
// checked-out worktree for tests.
package git_testbed

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/memfs"
	billy_util "github.com/go-git/go-billy/v6/util"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	git_world "github.com/s4wave/spacewave/db/git/world"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/sirupsen/logrus"
)

const (
	// RepoKey is the object key of the repository.
	RepoKey = "repo/demo"
	// WorktreeKey is the object key of its worktree.
	WorktreeKey = RepoKey + "/worktree"
	// WorkdirKey is the object key of the files of the worktree.
	WorkdirKey = RepoKey + "/workdir"
	// Branch is the checked-out branch.
	Branch = "master"
)

// Testbed is a World holding one repository and its worktree.
type Testbed struct {
	*world_testbed.Testbed

	// Logger is the test logger.
	Logger *logrus.Entry
	// WS is a World state over the engine, one transaction per call.
	WS world.WorldState
	// Files are the committed files by slash-separated path.
	Files map[string]string
	// Head is the hash of the initial commit.
	Head plumbing.Hash
}

// New builds a World whose repository holds one commit of files, checked out
// into a worktree. It releases the World when the test ends.
func New(t testing.TB, files map[string]string) *Testbed {
	// Build the World testbed on an in-memory volume.
	t.Helper()
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	btb, err := hydra_testbed.NewTestbed(ctx, le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	wtb, err := world_testbed.NewTestbed(btb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wtb.Release)

	// Register the filesystem and Git operations.
	for id, schema := range map[string]world.Schema{
		"git-testbed-unixfs": world.NewSchema(unixfs_world.UnixfsTypes),
		"git-testbed-git":    world.NewSchema(git_world.GitTypes),
	} {
		if _, err := wtb.Bus.AddController(ctx, world.NewLookupOpController(id, wtb.EngineID, schema.LookupOp), nil); err != nil {
			t.Fatal(err)
		}
	}

	// Create the repository with one commit of the files.
	tb := &Testbed{Testbed: wtb, Logger: le, WS: world.NewEngineWorldState(wtb.Engine, true), Files: files}
	sender := wtb.Volume.GetPeerID()
	if _, _, err := tb.WS.ApplyWorldOp(ctx, git_world.NewGitInitOp(RepoKey, nil, true, nil, nil), sender); err != nil {
		t.Fatal(err)
	}
	workdir := memfs.New()
	_, _, err = git_world.AccessWorldObjectRepo(ctx, tb.WS, RepoKey, true, nil, workdir, nil, func(repo *git.Repository) error {
		tb.Head, err = commitFiles(repo, workdir, files)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Check the commit out into a worktree.
	workdirRef := &unixfs_world.UnixfsRef{ObjectKey: WorkdirKey, FsType: unixfs_world.FSType_FSType_FS_NODE}
	checkout := &git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName(Branch), Force: true}
	if err := git_world.CreateWorldObjectWorktree(ctx, le, tb.WS, WorktreeKey, RepoKey, workdirRef, true, checkout, sender, time.Now()); err != nil {
		t.Fatal(err)
	}
	return tb
}

// commitFiles commits files to repo through workdir.
func commitFiles(repo *git.Repository, workdir billy.Filesystem, files map[string]string) (plumbing.Hash, error) {
	// Stage every file in a stable order.
	wt, err := repo.Worktree()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := billy_util.WriteFile(workdir, name, []byte(files[name]), fileMode(files[name])); err != nil {
			return plumbing.ZeroHash, err
		}
		if _, err := wt.Add(name); err != nil {
			return plumbing.ZeroHash, err
		}
	}

	// Commit them at a fixed time, so the hash is stable.
	return wt.Commit("initial commit", &git.CommitOptions{
		AllowEmptyCommits: true,
		Author:            &object.Signature{Name: "Test Author", Email: "author@example.com", When: time.Unix(1700000000, 0).UTC()},
	})
}

// WriteFiles writes the committed files beneath dir, as a mount of the
// worktree files would show them.
func (tb *Testbed) WriteFiles(t testing.TB, dir string) {
	t.Helper()
	for name, content := range tb.Files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), fileMode(content)); err != nil {
			t.Fatal(err)
		}
	}
}

// fileMode makes scripts executable.
func fileMode(content string) fs.FileMode {
	if len(content) > 2 && content[:2] == "#!" {
		return 0o755
	}
	return 0o644
}
