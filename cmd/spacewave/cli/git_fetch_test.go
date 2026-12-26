//go:build !js

package spacewave_cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/sirupsen/logrus"
)

func newTestGitEngine(t *testing.T) *world_block.Engine {
	t.Helper()
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.WarnLevel)
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	cursor, _, err := bucket_lookup.BuildEmptyCursor(ctx, tb.Bus, le, tb.StepFactorySet, tb.BucketId, tb.Volume.GetID(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cursor.Release)
	schema := world.NewSchema(git_world.GitTypes, git_block.GitTypes)
	eng, err := world_block.NewEngine(ctx, le, cursor, schema.LookupOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

func initTempGitRepo(t *testing.T) (string, *git.Repository, plumbing.Hash) {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("README.md"); err != nil {
		t.Fatal(err)
	}
	h, err := wt.Commit("initial", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir, repo, h
}

func TestFetchGitRepoToWorld(t *testing.T) {
	ctx := t.Context()
	eng := newTestGitEngine(t)

	srcDir, srcRepo, firstCommit := initTempGitRepo(t)
	objKey := "repo/cli-fetch"

	// Seed the World with a clone of the initial commit (stored origin = srcDir).
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		_, err := git_world.GitClone(
			ctx,
			ws,
			objKey,
			"",
			&git_block.CloneOpts{Url: srcDir, DisableCheckout: true},
			nil,
			nil,
			nil,
			nil,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Add a second commit to the local source repository.
	wt, err := srcRepo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "README.md"), []byte("v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("README.md"); err != nil {
		t.Fatal(err)
	}
	secondCommit, err := wt.Commit("second", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Without --remote-url, a stored local remote must be refused.
	if err := fetchGitRepoToWorld(ctx, eng, objKey, &git_block.FetchOpts{}); !errors.Is(err, ErrStoredLocalRemoteRefused) {
		t.Fatalf("fetch with stored local remote = %v, want ErrStoredLocalRemoteRefused", err)
	}

	// With explicit --remote-url, the caller fetches and publishes the new commit.
	if err := fetchGitRepoToWorld(ctx, eng, objKey, &git_block.FetchOpts{RemoteUrl: srcDir}); err != nil {
		t.Fatalf("fetch with explicit RemoteUrl failed: %v", err)
	}

	// Verify the second commit is now stored in the World repository.
	if err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := git_world.AccessWorldObjectRepo(ctx, ws, objKey, false, nil, nil, nil, func(repo *git.Repository) error {
			if _, err := repo.CommitObject(firstCommit); err != nil {
				return err
			}
			if _, err := repo.CommitObject(secondCommit); err != nil {
				return err
			}
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Configure a stored SSH remote and verify fetch without --remote-url refuses it.
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := git_world.AccessWorldObjectRepo(ctx, ws, objKey, true, nil, nil, nil, func(repo *git.Repository) error {
			_, err := repo.CreateRemote(&config.RemoteConfig{
				Name: "sshremote",
				URLs: []string{"ssh://git@example.invalid/org/private.git"},
			})
			return err
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := fetchGitRepoToWorld(ctx, eng, objKey, &git_block.FetchOpts{RemoteName: "sshremote"}); !errors.Is(err, ErrStoredSSHRemoteRefused) {
		t.Fatalf("fetch with stored ssh remote = %v, want ErrStoredSSHRemoteRefused", err)
	}
}
