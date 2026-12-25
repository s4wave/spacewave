package git_world

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/util"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/pkg/errors"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	transform_gzip "github.com/s4wave/spacewave/db/block/transform/gzip"
	bucket "github.com/s4wave/spacewave/db/bucket"
	git_block "github.com/s4wave/spacewave/db/git/block"
	"github.com/s4wave/spacewave/db/testbed"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block_engine "github.com/s4wave/spacewave/db/world/block/engine"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
	"github.com/zeebo/blake3"
)

// newGitWorldState starts a World engine on a fresh testbed with the git op
// handlers on its bus. It returns the World state, the sending peer, and a
// cleanup function that stops them.
func newGitWorldState(t *testing.T) (context.Context, *logrus.Entry, world.WorldState, func(), peer.ID) {
	// Report failures at the caller and configure debug logging.
	t.Helper()
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)

	// Start the storage testbed with the World engine factory.
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	tb.StaticResolver.AddFactory(world_block_engine.NewFactory(tb.Bus))

	// Derive the block encryption key and build the block transform.
	engineID := "test-world-engine"
	objectStoreID := "test-world-engine-store"
	encKey := make([]byte, 32)
	blake3.DeriveKey("hydra/test/git: git-worktree-batch_test.go", []byte(objectStoreID), encKey)
	xfrmConf, err := block_transform.NewConfig([]config.Config{
		&transform_gzip.Config{},
		&transform_blockenc.Config{
			BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
			Key:      encKey,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start the World engine in the testbed bucket.
	initWorldRef := &bucket.ObjectRef{
		BucketId:      tb.BucketId,
		TransformConf: xfrmConf,
	}
	busEngine, worldCtrlRef, err := world.StartEngine(
		ctx,
		tb.Bus,
		world_block_engine.NewConfig(
			engineID,
			tb.Volume.GetID(),
			tb.BucketId,
			objectStoreID,
			initWorldRef,
			xfrmConf,
			false,
		),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Provide the git op handlers to the bus.
	opc := world.NewLookupOpController("test-git-ops", engineID, world.NewSchema(GitTypes).LookupOp)
	relOpc, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Implement the World state with short-lived transactions on the engine
	// that the bus resolves.
	ws := world.NewEngineWorldState(busEngine, true)
	cleanup := func() {
		relOpc()
		worldCtrlRef.Release()
		tb.Release()
	}
	return ctx, le, ws, cleanup, tb.Volume.GetPeerID()
}

func createSourceRepo(t *testing.T) (string, plumbing.Hash, plumbing.Hash) {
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
	sig := &object.Signature{
		Name:  "Test",
		Email: "test@example.com",
		When:  time.Now(),
	}
	if err := os.WriteFile(filepath.Join(dir, "one.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("one.txt"); err != nil {
		t.Fatal(err)
	}
	firstHash, err := wt.Commit("first", &git.CommitOptions{
		Author:    sig,
		Committer: sig,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Remove("one.txt"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dir", "two.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("dir/two.txt"); err != nil {
		t.Fatal(err)
	}
	secondHash, err := wt.Commit("second", &git.CommitOptions{
		Author:    sig,
		Committer: sig,
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir, firstHash, secondHash
}

func assertWorktreeState(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	repoObjKey, worktreeObjKey string,
	ts time.Time,
	sender peer.ID,
	wantFiles map[string]string,
	wantMissing []string,
) {
	t.Helper()

	err := AccessWorldObjectRepoWithWorktree(
		ctx,
		le,
		ws,
		repoObjKey,
		worktreeObjKey,
		ts,
		false,
		sender,
		func(repo *git.Repository, workDir billy.Filesystem) error {
			wt, err := repo.Worktree()
			if err != nil {
				return err
			}
			status, err := wt.Status()
			if err != nil {
				return err
			}
			for path, fs := range status {
				if fs.Staging != git.Unmodified || fs.Worktree != git.Unmodified {
					return errors.Errorf("worktree not clean for %s: %c%c", path, fs.Staging, fs.Worktree)
				}
			}
			for path, want := range wantFiles {
				data, err := util.ReadFile(workDir, path)
				if err != nil {
					return err
				}
				if got := string(data); got != want {
					return errors.Errorf("file %s = %q, want %q", path, got, want)
				}
			}
			for _, path := range wantMissing {
				if _, err := workDir.Stat(path); err == nil {
					return errors.Errorf("expected %s to be absent", path)
				} else if !os.IsNotExist(err) {
					return err
				}
			}
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestGitWorktreeBatchCheckout(t *testing.T) {
	ctx, le, ws, cleanup, sender := newGitWorldState(t)
	defer cleanup()

	repoDir, firstHash, _ := createSourceRepo(t)
	repoKey := "repo/test"
	worktreeKey := repoKey + "/worktree"
	workdirKey := repoKey + "/workdir"
	opTs := unixfs_block.FillPlaceholderTimestamp(nil)
	ts := opTs.AsTime()

	workdirRef := &unixfs_world.UnixfsRef{
		ObjectKey: workdirKey,
		FsType:    unixfs_world.FSType_FSType_FS_NODE,
	}
	_, err := GitClone(
		ctx,
		ws,
		repoKey,
		sender,
		&git_block.CloneOpts{
			Url: repoDir,
		},
		nil,
		nil,
		&GitCreateWorktreeOp{
			ObjectKey:     worktreeKey,
			CreateWorkdir: true,
			WorkdirRef:    workdirRef,
			CheckoutOpts: &git_block.CheckoutOpts{
				Force: true,
			},
			Timestamp: opTs,
		},
		opTs,
	)
	if err != nil {
		t.Fatal(err)
	}

	assertWorktreeState(
		t,
		ctx,
		le,
		ws,
		repoKey,
		worktreeKey,
		ts,
		sender,
		map[string]string{"dir/two.txt": "two\n"},
		[]string{"one.txt"},
	)

	firstCommit, err := git_block.NewHash(firstHash)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = ws.ApplyWorldOp(
		ctx,
		&GitWorktreeCheckoutOp{
			ObjectKey:     worktreeKey,
			RepoObjectKey: repoKey,
			CheckoutOpts: &git_block.CheckoutOpts{
				Commit: firstCommit,
				Force:  true,
			},
			Timestamp: opTs,
		},
		sender,
	)
	if err != nil {
		t.Fatal(err)
	}

	assertWorktreeState(
		t,
		ctx,
		le,
		ws,
		repoKey,
		worktreeKey,
		ts,
		sender,
		map[string]string{"one.txt": "one\n"},
		[]string{"dir/two.txt"},
	)
}

// TestGitCreateWorktreeReplays checks that one create operation stores the same
// workdir and index each time it runs. Replay runs it again after a restart,
// and refuses every later write when the roots differ.
func TestGitCreateWorktreeReplays(t *testing.T) {
	checkWorktreeReplays(t, func(int) {})
}

// checkWorktreeReplays runs one create and one checkout twice, calling before
// with the number of each run, and fails t when the runs store different roots.
func checkWorktreeReplays(t *testing.T, before func(run int)) {
	t.Helper()
	ctx, _, ws, cleanup, sender := newGitWorldState(t)
	defer cleanup()

	// Clone a repository whose branch is not master.
	repoDir, _, _ := createSourceRepo(t)
	src, err := git.PlainOpen(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	head, err := src.Head()
	if err != nil {
		t.Fatal(err)
	}
	branch := plumbing.NewBranchReferenceName("trunk")
	if err := src.Storer.SetReference(plumbing.NewHashReference(branch, head.Hash())); err != nil {
		t.Fatal(err)
	}
	if err := src.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, branch)); err != nil {
		t.Fatal(err)
	}
	if err := src.Storer.RemoveReference(head.Name()); err != nil {
		t.Fatal(err)
	}
	repoKey := "repo/replay"
	opTs := unixfs_block.FillPlaceholderTimestamp(nil)
	cloneOpts := &git_block.CloneOpts{Url: repoDir, DisableCheckout: true}
	if _, err := GitClone(ctx, ws, repoKey, sender, cloneOpts, nil, nil, nil, opTs); err != nil {
		t.Fatal(err)
	}

	// Run the same create and checkout twice, far enough apart for new file times.
	roots := make([][2]string, 2)
	for i := range roots {
		before(i)
		key := []string{"first", "second"}[i]
		workdirRef := &unixfs_world.UnixfsRef{ObjectKey: key + "/workdir", FsType: unixfs_world.FSType_FSType_FS_NODE}
		create := NewGitCreateWorktreeOp(key, repoKey, workdirRef, true, &git_block.CheckoutOpts{}, false, opTs.AsTime())
		if _, _, err := ws.ApplyWorldOp(ctx, create, sender); err != nil {
			t.Fatal(err)
		}
		checkout := NewGitWorktreeCheckoutOp(key, repoKey, &git_block.CheckoutOpts{Force: true}, opTs.AsTime())
		if _, _, err := ws.ApplyWorldOp(ctx, checkout, sender); err != nil {
			t.Fatal(err)
		}
		for j, objKey := range []string{key, key + "/workdir"} {
			obj, err := world.MustGetObject(ctx, ws, objKey)
			if err != nil {
				t.Fatal(err)
			}
			ref, _, err := obj.GetRootRef(ctx)
			world.ReleaseObjectState(obj)
			if err != nil {
				t.Fatal(err)
			}
			roots[i][j] = ref.GetRootRef().MarshalString()
		}
		time.Sleep(20 * time.Millisecond)
	}
	if roots[0] != roots[1] {
		t.Fatalf("the same operations stored different roots: %v and %v", roots[0], roots[1])
	}
}

// TestGitCheckoutStoresGitMetadata checks that a checkout stores links as links,
// executable files as executable, and a file Git does not track as it was. One
// link leads to a file of this machine, whose content must not be stored.
func TestGitCheckoutStoresGitMetadata(t *testing.T) {
	ctx, le, ws, cleanup, sender := newGitWorldState(t)
	defer cleanup()

	// Commit a script, a link out of the repository and a link to nothing.
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("secret of this machine"), 0o600); err != nil {
		t.Fatal(err)
	}
	repoDir, firstHash, _ := createSourceRepo(t)
	src, err := git.PlainOpen(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	srcTree, err := src.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec
		t.Fatal(err)
	}
	links := map[string]string{"link": secret, "dir/missing": "../nothing", "odd": "./dir//../dir/"}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(repoDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"run.sh", "link", "dir/missing", "odd"} {
		if _, err := srcTree.Add(name); err != nil {
			t.Fatal(err)
		}
	}
	sig := &object.Signature{Name: "Test", Email: "test@example.com", When: time.Now()}
	linksHash, err := srcTree.Commit("links", &git.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		t.Fatal(err)
	}

	// Clone it, and create a worktree of the commit.
	const repoKey, worktreeKey = "repo/meta", "repo/meta/worktree"
	opTs := unixfs_block.FillPlaceholderTimestamp(nil)
	workdirRef := &unixfs_world.UnixfsRef{ObjectKey: "repo/meta/workdir", FsType: unixfs_world.FSType_FSType_FS_NODE}
	create := NewGitCreateWorktreeOp(worktreeKey, repoKey, workdirRef, true, &git_block.CheckoutOpts{}, false, opTs.AsTime())
	if _, err := GitClone(ctx, ws, repoKey, sender, &git_block.CloneOpts{Url: repoDir}, nil, nil, create, opTs); err != nil {
		t.Fatal(err)
	}

	// Access the stored workdir, and check the entries Git tracks in it.
	access := func(write bool, cb func(workDir billy.Filesystem) error) {
		t.Helper()
		err := AccessWorldObjectRepoWithWorktree(ctx, le, ws, repoKey, worktreeKey, opTs.AsTime(), write, sender,
			func(_ *git.Repository, workDir billy.Filesystem) error { return cb(workDir) })
		if err != nil {
			t.Fatal(err)
		}
	}
	checkStored := func() {
		t.Helper()
		assertWorktreeState(t, ctx, le, ws, repoKey, worktreeKey, opTs.AsTime(), sender, map[string]string{"dir/two.txt": "two\n"}, nil)
		access(false, func(workDir billy.Filesystem) error {
			for name, target := range links {
				got, err := workDir.Readlink(name)
				if err != nil {
					return errors.Wrap(err, name)
				}
				if got != target {
					return errors.Errorf("link %s leads to %q, want %q", name, got, target)
				}
			}
			for name, want := range map[string]os.FileMode{"run.sh": 0o755, "dir/two.txt": 0o644} {
				info, err := workDir.Lstat(name)
				if err != nil {
					return err
				}
				if info.Mode() != want {
					return errors.Errorf("%s has mode %v, want %v", name, info.Mode(), want)
				}
			}
			return nil
		})
	}
	checkStored()

	// Add a private file that Git does not track.
	access(true, func(workDir billy.Filesystem) error {
		return util.WriteFile(workDir, "private.txt", []byte("mine"), 0o600)
	})

	// Check out a commit without the links and back, with each way to treat local
	// changes. There are none, so none of them may refuse. The last two leave the
	// files alone.
	for _, opts := range []struct {
		hash        plumbing.Hash
		force, keep bool
	}{
		{hash: firstHash, force: true},
		{hash: linksHash, force: true},
		{hash: firstHash},
		{hash: linksHash},
		{hash: firstHash, keep: true},
		{hash: linksHash, keep: true},
	} {
		commit, err := git_block.NewHash(opts.hash)
		if err != nil {
			t.Fatal(err)
		}
		op := NewGitWorktreeCheckoutOp(worktreeKey, repoKey, &git_block.CheckoutOpts{Commit: commit, Force: opts.force, Keep: opts.keep}, opTs.AsTime().Add(time.Hour))
		if _, _, err := ws.ApplyWorldOp(ctx, op, sender); err != nil {
			t.Fatalf("check out %+v: %v", opts, err)
		}
	}
	access(false, func(workDir billy.Filesystem) error {
		info, err := workDir.Lstat("private.txt")
		if err != nil {
			return err
		}
		if info.Mode() != 0o600 || !info.ModTime().Equal(opTs.AsTime()) {
			return errors.Errorf("an untracked file became %v of %v", info.Mode(), info.ModTime())
		}
		return nil
	})

	// The links and the script came back as they were.
	access(true, func(workDir billy.Filesystem) error { return workDir.Remove("private.txt") })
	checkStored()
}
