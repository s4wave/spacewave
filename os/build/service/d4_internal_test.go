package os_build_service

import (
	"context"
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

// TestD4StoreBuildRunRecordTransactionalRevsAndVerifyPackageTree verifies:
//  1. storeBuildRunRecord sets BuildRunRecordTypeID atomically on create
//     (object rev 1, zero untyped intermediate state for WaitSeqno watchers)
//     and on update (object rev +1, seqno +1, including repairing untyped records).
//  2. Canceled-context storeBuildRunRecord commits neither object nor type quad
//     and leaves World seqno unchanged.
//  3. A UnixFS object written by os_build.StoreFSAsWorldObject carries
//     unixfs_world.FSNodeTypeID and is accepted directly by verifyPackageTreeObject.
func TestD4StoreBuildRunRecordTransactionalRevsAndVerifyPackageTree(t *testing.T) {
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatalf("forge_testbed.Default: %v", err)
	}
	defer tb.Release()
	engine := tb.Engine
	ws := tb.WorldState

	// 1. Fresh storeBuildRunRecord commits block + BuildRunRecordTypeID atomically:
	// concurrent WaitSeqno watcher immediately sees BuildRunRecordTypeID and rev=1.
	rec := &BuildRunRecord{
		RunId:         "run-d4-atomic",
		ChildSpaceId:  "child-d4",
		ParentSpaceId: "parent-d4",
		WorkspaceKey:  "os/workspace/d4",
	}
	key := runRecordKey(rec.GetRunId())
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
		got, gerr := world_types.GetObjectType(ctx, ws, key)
		if gerr != nil {
			watchErrCh <- gerr
			return
		}
		watchTypeCh <- got
	}()

	if err := storeBuildRunRecord(ctx, engine, rec); err != nil {
		t.Fatalf("storeBuildRunRecord(create): %v", err)
	}
	select {
	case werr := <-watchErrCh:
		t.Fatalf("WaitSeqno watcher error: %v", werr)
	case watchedType := <-watchTypeCh:
		if watchedType != BuildRunRecordTypeID {
			t.Fatalf("watcher observed intermediate type %q on first wakeup, want %q", watchedType, BuildRunRecordTypeID)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for WaitSeqno watcher")
	}
	_, rev1, err := world.LookupRootRef(ctx, engine, key)
	if err != nil || rev1 != 1 {
		t.Fatalf("LookupRootRef(create) rev = %d, err=%v; want 1", rev1, err)
	}

	// 2. Updating the record advances object rev 1 -> 2 and seqno by exactly 1
	// (matching type quad retained with no redundant quad write).
	seq1, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(1): %v", err)
	}
	recUpdated := rec.CloneVT()
	recUpdated.GraphAuditVerified = true
	if err := storeBuildRunRecord(ctx, engine, recUpdated); err != nil {
		t.Fatalf("storeBuildRunRecord(update): %v", err)
	}
	seq2, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(2): %v", err)
	}
	if seq2 != seq1+1 {
		t.Fatalf("update storeBuildRunRecord seqno = %d, want %d", seq2, seq1+1)
	}
	_, rev2, err := world.LookupRootRef(ctx, engine, key)
	if err != nil || rev2 != 2 {
		t.Fatalf("LookupRootRef(update) rev = %d, err=%v; want 2", rev2, err)
	}
	if err := world_types.CheckObjectType(ctx, ws, key, BuildRunRecordTypeID); err != nil {
		t.Fatalf("CheckObjectType after update: %v", err)
	}

	// Seed an untyped legacy BuildRunRecord and verify:
	// (a) identical-payload repair sets BuildRunRecordTypeID while preserving rev=1,
	// (b) a subsequent content update advances rev 1 -> 2 and seqno by 1.
	legacyRec := &BuildRunRecord{
		RunId:         "run-d4-legacy",
		ChildSpaceId:  "child-d4",
		ParentSpaceId: "parent-d4",
	}
	legacyKey := runRecordKey(legacyRec.GetRunId())
	if err := world.ExecTransaction(ctx, engine, true, func(txCtx context.Context, txWS world.WorldState) error {
		obj, _, cerr := world.CreateWorldObject(txCtx, txWS, legacyKey, func(bcs *block.Cursor) error {
			bcs.SetBlock(legacyRec, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		return cerr
	}); err != nil {
		t.Fatalf("seed untyped legacy record: %v", err)
	}
	if err := storeBuildRunRecord(ctx, engine, legacyRec); err != nil {
		t.Fatalf("storeBuildRunRecord(repair identical): %v", err)
	}
	if gotType, err := world_types.GetObjectType(ctx, ws, legacyKey); err != nil || gotType != BuildRunRecordTypeID {
		t.Fatalf("repaired legacy record type = %q (err=%v), want %q", gotType, err, BuildRunRecordTypeID)
	}
	legacyMut := legacyRec.CloneVT()
	legacyMut.HandoffCompleted = true
	if err := storeBuildRunRecord(ctx, engine, legacyMut); err != nil {
		t.Fatalf("storeBuildRunRecord(update repaired): %v", err)
	}
	_, legacyRev, err := world.LookupRootRef(ctx, engine, legacyKey)
	if err != nil || legacyRev != 2 {
		t.Fatalf("updated legacy record rev = %d, err=%v; want 2", legacyRev, err)
	}

	// 3. Failure atomicity: canceled context commits neither object nor type quad.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	seqBeforeCancel, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(before cancel): %v", err)
	}
	abortedRec := &BuildRunRecord{RunId: "run-d4-canceled", ChildSpaceId: "child-d4", ParentSpaceId: "parent-d4"}
	if err := storeBuildRunRecord(cancelCtx, engine, abortedRec); err == nil {
		t.Fatalf("storeBuildRunRecord(canceled ctx) unexpectedly succeeded")
	}
	seqAfterCancel, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno(after cancel): %v", err)
	}
	if seqAfterCancel != seqBeforeCancel {
		t.Fatalf("canceled storeBuildRunRecord advanced seqno from %d to %d", seqBeforeCancel, seqAfterCancel)
	}
	abortedKey := runRecordKey(abortedRec.GetRunId())
	if exists, err := ws.HasObject(ctx, abortedKey); err != nil || exists {
		t.Fatalf("canceled storeBuildRunRecord left object: exists=%v err=%v", exists, err)
	}
	if gotType, err := world_types.GetObjectType(ctx, ws, abortedKey); err != nil || gotType != "" {
		t.Fatalf("canceled storeBuildRunRecord left type quad %q (err=%v)", gotType, err)
	}

	// 4. Promoted/stored UnixFS object passes verifyPackageTreeObject directly.
	promotedKey := "os/releases/d4-pkg-tree"
	promotedRef, err := os_build.StoreFSAsWorldObject(ctx, engine, promotedKey, fstest.MapFS{
		"package/demo/Config.in": {Data: []byte("config BR2_PACKAGE_DEMO\n\tbool \"demo\"\n"), Mode: 0o644},
	}, time.Unix(1700000200, 0).UTC())
	if err != nil {
		t.Fatalf("StoreFSAsWorldObject(promotedKey): %v", err)
	}
	if gotType, err := world_types.GetObjectType(ctx, ws, promotedKey); err != nil || gotType != unixfs_world.FSNodeTypeID {
		t.Fatalf("promotedKey type = %q (err=%v), want %q", gotType, err, unixfs_world.FSNodeTypeID)
	}
	resolved, err := verifyPackageTreeObject(ctx, ws, "pkg-tree-0", promotedKey, promotedRef.MarshalString())
	if err != nil {
		t.Fatalf("verifyPackageTreeObject rejected promoted UnixFS object: %v", err)
	}
	if resolved.SourceKey != promotedKey || resolved.Pin != promotedRef.MarshalString() {
		t.Fatalf("verifyPackageTreeObject mismatch: %+v", resolved)
	}
}
