package os_build_test

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/s4wave/spacewave/db/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_build "github.com/s4wave/spacewave/os/build"
)

// TestD4StoreUnixFSWorldObjectTransactionalTypeAtomicityAndRevs verifies that
// storeUnixFSWorldObject writes both the UnixFS tree and unixfs/fs-node World
// TypeID atomically in one transaction (object rev +1, zero intermediate
// untyped revision visible to watchers), repairs stale/missing types on
// overwrite, and rolls back completely without advancing seqno, rev, or
// creating orphaned type quads when population fails.
func TestD4StoreUnixFSWorldObjectTransactionalTypeAtomicityAndRevs(t *testing.T) {
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatalf("forge_testbed.Default: %v", err)
	}
	defer tb.Release()
	engine := tb.Engine
	ws := tb.WorldState
	ts := time.Unix(1700000100, 0).UTC()

	// 1. Fresh creation commits object + FSNodeTypeID atomically: a concurrent
	// WaitSeqno watcher sees FSNodeTypeID on its very first wakeup (never untyped)
	// and object rev starts at 1.
	seq0, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(0): %v", err)
	}
	watchTypeCh := make(chan string, 1)
	watchErrCh := make(chan error, 1)
	go func() {
		if _, werr := ws.WaitSeqno(ctx, seq0+1); werr != nil {
			watchErrCh <- werr
			return
		}
		got, gerr := world_types.GetObjectType(ctx, ws, "os/promoted/d4-fresh")
		if gerr != nil {
			watchErrCh <- gerr
			return
		}
		watchTypeCh <- got
	}()

	goodFS := fstest.MapFS{
		"images/bzImage": {Data: []byte("kernel-bytes"), Mode: 0o644},
		"images/info":    {Data: []byte("ok\n"), Mode: 0o644},
	}
	ref1, err := os_build.StoreFSAsWorldObject(ctx, engine, "os/promoted/d4-fresh", goodFS, ts)
	if err != nil {
		t.Fatalf("StoreFSAsWorldObject(fresh): %v", err)
	}
	select {
	case werr := <-watchErrCh:
		t.Fatalf("WaitSeqno watcher error: %v", werr)
	case watchedType := <-watchTypeCh:
		if watchedType != unixfs_world.FSNodeTypeID {
			t.Fatalf("watcher observed intermediate type %q on first wakeup, want %q", watchedType, unixfs_world.FSNodeTypeID)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for WaitSeqno watcher")
	}

	_, rev1, err := world.LookupRootRef(ctx, engine, "os/promoted/d4-fresh")
	if err != nil || rev1 != 1 {
		t.Fatalf("LookupRootRef(fresh) rev = %d, err=%v; want 1", rev1, err)
	}
	if err := world_types.CheckObjectType(ctx, ws, "os/promoted/d4-fresh", unixfs_world.FSNodeTypeID); err != nil {
		t.Fatalf("CheckObjectType(fresh): %v", err)
	}
	fsType, isSet, err := unixfs_world.LookupFsType(ctx, ws, "os/promoted/d4-fresh")
	if err != nil || !isSet || fsType != unixfs_world.FSType_FSType_FS_NODE {
		t.Fatalf("LookupFsType(fresh) = (%v, %v, %v), want (FS_NODE, true, nil)", fsType, isSet, err)
	}
	manifest, err := os_build.InspectUnixFSTree(ctx, ws, "d4-fresh", ref1)
	if err != nil || manifest.EntryCount != 2 {
		t.Fatalf("InspectUnixFSTree(fresh) = %+v, err=%v; want 2 entries", manifest, err)
	}

	// 1b. Overwriting the same already-typed key bumps object rev by 1 and seqno by 1
	// (SetObjectType retains the matching quad without a redundant quad write).
	seqBeforeSameOverwrite, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(before same overwrite): %v", err)
	}
	if _, err := os_build.StoreFSAsWorldObject(ctx, engine, "os/promoted/d4-fresh", goodFS, ts.Add(time.Second)); err != nil {
		t.Fatalf("StoreFSAsWorldObject(same-type overwrite): %v", err)
	}
	seqAfterSameOverwrite, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(after same overwrite): %v", err)
	}
	if seqAfterSameOverwrite != seqBeforeSameOverwrite+1 {
		t.Fatalf("same-type overwrite seqno = %d, want %d (no redundant quad write)", seqAfterSameOverwrite, seqBeforeSameOverwrite+1)
	}
	_, rev2, err := world.LookupRootRef(ctx, engine, "os/promoted/d4-fresh")
	if err != nil || rev2 != 2 {
		t.Fatalf("LookupRootRef(same-type overwrite) rev = %d, err=%v; want 2", rev2, err)
	}

	// 2. Overwriting an existing object with a stale/wrong type repairs the TypeID
	// atomically in one transaction (object rev advances 1 -> 2, zero stale quads).
	staleKey := "os/promoted/d4-stale"
	if err := world.ExecTransaction(ctx, engine, true, func(txCtx context.Context, txWS world.WorldState) error {
		obj, _, cerr := world.CreateWorldObject(txCtx, txWS, staleKey, func(bcs *block.Cursor) error {
			return nil
		})
		world.ReleaseObjectState(obj)
		if cerr != nil {
			return cerr
		}
		return world_types.SetObjectType(txCtx, txWS, staleKey, "custom/stale-type")
	}); err != nil {
		t.Fatalf("seed stale typed object: %v", err)
	}
	_, staleRevBefore, err := world.LookupRootRef(ctx, engine, staleKey)
	if err != nil || staleRevBefore != 1 {
		t.Fatalf("seeded staleKey rev = %d, err=%v; want 1", staleRevBefore, err)
	}
	if _, err := os_build.StoreFSAsWorldObject(ctx, engine, staleKey, goodFS, ts.Add(2*time.Second)); err != nil {
		t.Fatalf("StoreFSAsWorldObject(overwrite stale): %v", err)
	}
	_, staleRevAfter, err := world.LookupRootRef(ctx, engine, staleKey)
	if err != nil || staleRevAfter != 2 {
		t.Fatalf("overwritten staleKey rev = %d, err=%v; want 2", staleRevAfter, err)
	}
	if gotType, err := world_types.GetObjectType(ctx, ws, staleKey); err != nil || gotType != unixfs_world.FSNodeTypeID {
		t.Fatalf("GetObjectType(overwrite stale) = %q, err=%v; want %q", gotType, err, unixfs_world.FSNodeTypeID)
	}

	// 3. Failure atomicity on new key: escaping symlink fails without advancing seqno,
	// creating the object, or leaving an orphaned type quad.
	badFS := fstest.MapFS{
		"ok.txt": {Data: []byte("ok"), Mode: 0o644},
		"escape": {Data: []byte("../outside"), Mode: fs.ModeSymlink | 0o777},
	}
	seqBeforeFailNew, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(before fail new): %v", err)
	}
	if _, err := os_build.StoreFSAsWorldObject(ctx, engine, "os/promoted/d4-aborted", badFS, ts); !errors.Is(err, os_build.ErrSymlinkEscape) {
		t.Fatalf("StoreFSAsWorldObject(bad new) err = %v, want ErrSymlinkEscape", err)
	}
	seqAfterFailNew, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(after fail new): %v", err)
	}
	if seqAfterFailNew != seqBeforeFailNew {
		t.Fatalf("failed create advanced seqno from %d to %d", seqBeforeFailNew, seqAfterFailNew)
	}
	if exists, err := ws.HasObject(ctx, "os/promoted/d4-aborted"); err != nil || exists {
		t.Fatalf("failed create left object behind: exists=%v err=%v", exists, err)
	}
	if gotType, err := world_types.GetObjectType(ctx, ws, "os/promoted/d4-aborted"); err != nil || gotType != "" {
		t.Fatalf("failed create left orphaned type quad %q (err=%v)", gotType, err)
	}

	// 4. Failure atomicity on existing key: failed overwrite preserves prior seqno,
	// prior object rev, and prior TypeID untouched.
	priorKey := "os/promoted/d4-preserved"
	if err := world.ExecTransaction(ctx, engine, true, func(txCtx context.Context, txWS world.WorldState) error {
		obj, _, cerr := world.CreateWorldObject(txCtx, txWS, priorKey, func(bcs *block.Cursor) error {
			return nil
		})
		world.ReleaseObjectState(obj)
		if cerr != nil {
			return cerr
		}
		return world_types.SetObjectType(txCtx, txWS, priorKey, "custom/original-type")
	}); err != nil {
		t.Fatalf("seed priorKey: %v", err)
	}
	seqBeforeFailOverwrite, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(before fail overwrite): %v", err)
	}
	_, priorRevBefore, err := world.LookupRootRef(ctx, engine, priorKey)
	if err != nil || priorRevBefore != 1 {
		t.Fatalf("priorKey rev before = %d, err=%v; want 1", priorRevBefore, err)
	}
	if _, err := os_build.StoreFSAsWorldObject(ctx, engine, priorKey, badFS, ts); !errors.Is(err, os_build.ErrSymlinkEscape) {
		t.Fatalf("StoreFSAsWorldObject(bad overwrite) err = %v, want ErrSymlinkEscape", err)
	}
	seqAfterFailOverwrite, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(after fail overwrite): %v", err)
	}
	if seqAfterFailOverwrite != seqBeforeFailOverwrite {
		t.Fatalf("failed overwrite advanced seqno from %d to %d", seqBeforeFailOverwrite, seqAfterFailOverwrite)
	}
	_, priorRevAfter, err := world.LookupRootRef(ctx, engine, priorKey)
	if err != nil || priorRevAfter != priorRevBefore {
		t.Fatalf("failed overwrite changed priorKey rev from %d to %d (err=%v)", priorRevBefore, priorRevAfter, err)
	}
	if gotType, err := world_types.GetObjectType(ctx, ws, priorKey); err != nil || gotType != "custom/original-type" {
		t.Fatalf("failed overwrite mutated prior type to %q (err=%v), want custom/original-type", gotType, err)
	}
}
