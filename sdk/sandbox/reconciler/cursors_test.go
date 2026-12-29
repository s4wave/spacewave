package s4wave_sandbox_reconciler

import (
	"testing"

	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_container "github.com/s4wave/spacewave/os/container"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
	git_testbed "github.com/s4wave/spacewave/sdk/git/testbed"
)

// TestResolveGitMount verifies that a Git mount serves the worktree, that only a
// writable one offers the Git RPCs, and that a missing worktree is refused.
func TestResolveGitMount(t *testing.T) {
	// Describe a sandbox with the worktree at /work.
	tb := git_testbed.New(t, map[string]string{"a.txt": "a\n"})
	reconciler := New(tb.Logger, tb.Bus, tb.Engine, tb.WS, "", "forge/worker/1", "device/a", nil, nil)
	resolve := func(source string, readOnly bool) (*forge_sandbox.StartRequest, error) {
		cursors, err := reconciler.resolveCursors(t.Context(), &forge_sandbox.SandboxSpec{Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR, Source: source, Target: "/work/.git", ReadOnly: readOnly},
		}})
		if err != nil {
			return nil, err
		}
		t.Cleanup(cursors.release)
		req := &forge_sandbox.StartRequest{}
		cursors.apply(req)
		return req, nil
	}

	// A writable mount offers the RPCs of the worktree.
	req, err := resolve(git_testbed.WorktreeKey, false)
	if err != nil {
		t.Fatal(err)
	}
	if req.MountCursors["/work/.git"] == nil || req.GitRPC == nil {
		t.Fatalf("a writable mount resolved to %+v", req)
	}
	payload, err := req.GitRPC(t.Context(), s4wave_git.SRPCGitWorktreeResourceServiceServiceID, "GetWorktreeInfo", nil)
	if err != nil {
		t.Fatal(err)
	}
	info := &s4wave_git.GetWorktreeInfoResponse{}
	if err := info.UnmarshalVT(payload); err != nil || info.GetHeadCommitHash() != tb.Head.String() {
		t.Fatalf("worktree info %v, %v", info, err)
	}

	// A read-only mount offers none.
	req, err = resolve(git_testbed.WorktreeKey, true)
	if err != nil {
		t.Fatal(err)
	}
	if req.MountCursors["/work/.git"] == nil || req.GitRPC != nil {
		t.Fatalf("a read-only mount resolved to %+v", req)
	}

	// A missing worktree fails before the sandbox starts.
	if _, err := resolve("repo/missing", false); err == nil {
		t.Fatal("resolved a missing worktree")
	}
}

// TestResolveReadOnlyUnixFSMountDiscardsWrites verifies that a read-only UnixFS
// mount resolves with no Space writer, allows ephemeral writes when layered in
// a CoW overlay, leaves the Space World object untouched, and discards all
// changes when the sandbox overlay is released.
func TestResolveReadOnlyUnixFSMountDiscardsWrites(t *testing.T) {
	ctx := t.Context()
	tb := git_testbed.New(t, map[string]string{"hello.txt": "original\n"})

	// Record the Space UnixFS object root revision before the sandbox starts.
	beforeObj, found, err := tb.WS.GetObject(ctx, git_testbed.WorkdirKey)
	if err != nil || !found {
		t.Fatalf("GetObject(%s): found=%v err=%v", git_testbed.WorkdirKey, found, err)
	}
	beforeRef, beforeRev, err := beforeObj.GetRootRef(ctx)
	world.ReleaseObjectState(beforeObj)
	if err != nil {
		t.Fatalf("GetRootRef: %v", err)
	}

	// Resolve MOUNT_KIND_UNIXFS with ReadOnly: true.
	reconciler := New(tb.Logger, tb.Bus, tb.Engine, tb.WS, "", "forge/worker/1", "device/a", nil, nil)
	cursors, err := reconciler.resolveCursors(ctx, &forge_sandbox.SandboxSpec{
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: git_testbed.WorkdirKey, Target: "/workspace", ReadOnly: true},
		},
	})
	if err != nil {
		t.Fatalf("resolveCursors: %v", err)
	}
	defer cursors.release()

	roCursor := cursors.Cursors["/workspace"]
	if roCursor == nil {
		t.Fatal("missing /workspace cursor")
	}

	// Direct writes to the read-only Space cursor must be refused.
	roSrv, err := unixfs_s4fs.NewServer(roCursor, 2)
	if err != nil {
		t.Fatalf("NewServer(roCursor): %v", err)
	}
	roSrv.SetReadOnly(false)
	denied := roSrv.Handle(ctx, unixfs_s4fs.Request{
		ID: 1, Gen: roSrv.Generation(), Op: unixfs_s4fs.OpCreate,
		Inode: unixfs_s4fs.RootInode, Name: "forbidden.txt", Mode: 0o644,
	})
	roSrv.Close()
	if denied.Err == unixfs_s4fs.ErrOK {
		t.Fatal("direct write to read-only Space cursor succeeded, want error")
	}

	// Layering in NewWritableRootCursor (as exec_linux.go does for CoW mounts)
	// allows creating and modifying temp files inside the sandbox.
	overlay, upper, err := os_container.NewWritableRootCursor(roCursor, nil)
	if err != nil {
		t.Fatalf("NewWritableRootCursor: %v", err)
	}
	srv, err := unixfs_s4fs.NewServer(overlay, 2)
	if err != nil {
		t.Fatalf("NewServer(overlay): %v", err)
	}
	srv.SetReadOnly(false)
	gen := srv.Generation()
	created := srv.Handle(ctx, unixfs_s4fs.Request{
		ID: 1, Gen: gen, Op: unixfs_s4fs.OpCreate,
		Inode: unixfs_s4fs.RootInode, Name: "scratch.tmp", Mode: 0o644,
	})
	if created.Err != unixfs_s4fs.ErrOK {
		t.Fatalf("OpCreate scratch.tmp: %+v", created)
	}
	written := srv.Handle(ctx, unixfs_s4fs.Request{
		ID: 2, Gen: gen, Op: unixfs_s4fs.OpWritePage,
		Inode: created.Inode, Offset: 0, Data: []byte("ephemeral\n"),
	})
	if written.Err != unixfs_s4fs.ErrOK {
		t.Fatalf("OpWritePage scratch.tmp: %+v", written)
	}
	lookupOrig := srv.Handle(ctx, unixfs_s4fs.Request{
		ID: 3, Gen: gen, Op: unixfs_s4fs.OpLookup,
		Inode: unixfs_s4fs.RootInode, Name: "hello.txt",
	})
	srv.Close()
	if lookupOrig.Err != unixfs_s4fs.ErrOK {
		t.Fatalf("OpLookup hello.txt through overlay: %+v", lookupOrig)
	}

	// Zero writes reached the Space World object.
	afterObj, found, err := tb.WS.GetObject(ctx, git_testbed.WorkdirKey)
	if err != nil || !found {
		t.Fatalf("GetObject after write: found=%v err=%v", found, err)
	}
	afterRef, afterRev, err := afterObj.GetRootRef(ctx)
	world.ReleaseObjectState(afterObj)
	if err != nil {
		t.Fatalf("GetRootRef after write: %v", err)
	}
	if afterRev != beforeRev || !afterRef.EqualVT(beforeRef) {
		t.Fatalf("Space object mutated: rev %d->%d ref %v->%v", beforeRev, afterRev, beforeRef, afterRef)
	}

	// Releasing the ephemeral upper layer discards all changes on restart.
	upper.Release()
	overlay2, upper2, err := os_container.NewWritableRootCursor(roCursor, nil)
	if err != nil {
		t.Fatalf("second NewWritableRootCursor: %v", err)
	}
	defer upper2.Release()
	ops2, err := overlay2.GetCursorOps(ctx)
	if err != nil {
		t.Fatalf("overlay2.GetCursorOps: %v", err)
	}
	if _, err := ops2.Lookup(ctx, "scratch.tmp"); err == nil {
		t.Fatal("scratch.tmp persisted after overlay release")
	}
	if _, err := ops2.Lookup(ctx, "hello.txt"); err != nil {
		t.Fatalf("hello.txt missing after overlay release: %v", err)
	}
}
