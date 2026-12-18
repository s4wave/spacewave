package git_world

import (
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	git_block "github.com/s4wave/spacewave/db/git/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/hash"
)

// TestGitHelperRefusals pins that the git helpers an operation applies refuse
// what the operation and the World decide as a *world.OpRefusedError.
func TestGitHelperRefusals(t *testing.T) {
	// Start a World testbed.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Store a block that is not a repository and read its root reference.
	created, _, err := world.CreateWorldObject(ctx, tb.WorldState, "example/not-a-repo", func(bcs *block.Cursor) error {
		bcs.SetBlock(block_mock.NewExample("not a repository"), true)
		return nil
	})
	world.ReleaseObjectState(created)
	if err != nil {
		t.Fatal(err)
	}
	notRepo, _, err := world.LookupRootRef(ctx, tb.Engine, "example/not-a-repo")
	if err != nil {
		t.Fatal(err)
	}

	// A reference that is not a repository is refused.
	if _, err := ValidateOrCreateRepo(ctx, tb.WorldState.AccessWorldState, notRepo); !world.IsOpRefusedError(err) {
		t.Fatalf("a block that is not a repository: %v, want a refusal", err)
	}

	// A checkout of an invalid commit hash is refused.
	opts := &git_block.CheckoutOpts{Commit: &hash.Hash{HashType: git_block.GitHashType, Hash: []byte("short")}}
	if _, err := opts.BuildCheckoutOpts(); !world.IsOpRefusedError(err) {
		t.Fatalf("invalid commit hash: %v, want a refusal", err)
	}

	// A worktree whose workdir is absent and not created is refused.
	workdir := &unixfs_world.UnixfsRef{ObjectKey: "missing-fs"}
	err = CreateWorldObjectWorktree(ctx, nil, tb.WorldState, "wt", "repo", workdir, false, nil, tb.Volume.GetPeerID(), time.Now())
	if !world.IsOpRefusedError(err) || !errors.Is(err, world.ErrObjectNotFound) {
		t.Fatalf("missing workdir: %v, want a refusal wrapping ErrObjectNotFound", err)
	}

	// An object with no workdir edge is refused.
	if _, err := WorktreeLookupWorkdirRef(ctx, tb.WorldState, "wt-missing"); !world.IsOpRefusedError(err) || !errors.Is(err, world.ErrQuadNotFound) {
		t.Fatalf("no workdir edge: %v, want a refusal wrapping ErrQuadNotFound", err)
	}
}
