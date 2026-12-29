//go:build !js && !windows

package space_backup_restore_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/util/ulid"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
)

// mountWithPriv mounts the newest backup snapshot using a direct private key.
func mountWithPriv(
	t *testing.T,
	fx *backupFixture,
	srv *gdrivetest.Server,
	prefix string,
) *space_backup_restore.MountedBackup {
	t.Helper()
	client := newDriveClient(t, srv, nil)
	mounted, err := space_backup_restore.Mount(
		t.Context(),
		fx.le,
		client,
		"",
		prefix,
		"",
		func(index *space_backup.Index) (*space_backup.Snapshot, error) {
			return space_backup.Unseal(index, []crypto.PrivKey{fx.priv})
		},
	)
	if err != nil {
		t.Fatalf("Mount failed: %v", err)
	}
	t.Cleanup(func() {
		if err := mounted.Close(); err != nil {
			t.Errorf("close mounted backup: %v", err)
		}
	})
	return mounted
}

// TestRestoreAllRejectsSymlinksAndOverlappingKeys verifies that RestoreAll,
// RestoreUnixFS, and RestoreGitRepo refuse symlink targets, symlink ancestor
// components inside destDir, and overlapping ancestor/descendant object keys
// before writing any files outside destDir.
func TestRestoreAllRejectsSymlinksAndOverlappingKeys(t *testing.T) {
	// Part 1: Overlapping object keys ("a" containing symlink sub->outsideDir,
	// and "a/sub/evil") must be rejected before writing anything outside destDir.
	ctx := t.Context()
	fx := newBackupFixture(t)
	outsideDir := t.TempDir()
	ws := world.NewEngineWorldState(fx.engine, true)
	if _, _, err := unixfs_world.FsInit(ctx, ws, "", "a", unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	writerA, _ := unixfs_world.NewFSCursorWithWriterContext(ctx, fx.le, ws, "a", unixfs_world.FSType_FSType_FS_NODE, "")
	handleA, err := unixfs.NewFSHandle(writerA)
	if err != nil {
		writerA.Release()
		t.Fatal(err)
	}
	bfsA := unixfs_billy.NewBillyFS(ctx, handleA, "", time.Unix(1700000000, 0))
	if err := bfsA.Symlink(outsideDir, "sub"); err != nil {
		handleA.Release()
		writerA.Release()
		t.Fatal(err)
	}
	handleA.Release()
	writerA.Release()
	if _, _, err := unixfs_world.FsInit(ctx, ws, "", "a/sub/evil", unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	writerEvil, _ := unixfs_world.NewFSCursorWithWriterContext(ctx, fx.le, ws, "a/sub/evil", unixfs_world.FSType_FSType_FS_NODE, "")
	handleEvil, err := unixfs.NewFSHandle(writerEvil)
	if err != nil {
		writerEvil.Release()
		t.Fatal(err)
	}
	evilFiles := fstest.MapFS{
		"pwned.txt": &fstest.MapFile{Data: []byte("escaped"), Mode: 0o644, ModTime: time.Unix(1700000000, 0)},
	}
	if err := unixfs_sync.SyncFromFS(ctx, handleEvil, evilFiles, unixfs_sync.DeleteMode_DeleteMode_NONE, nil); err != nil {
		handleEvil.Release()
		writerEvil.Release()
		t.Fatal(err)
	}
	handleEvil.Release()
	writerEvil.Release()
	if _, err := fx.engine.Sync(ctx); err != nil {
		t.Fatal(err)
	}

	// Back up and mount the Space containing overlapping keys.
	srv := gdrivetest.New(t)
	client := newDriveClient(t, srv, nil)
	pass := newPass(t, fx, client, newLocal(), "overlap-dest")
	if _, err := pass.Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	mounted := mountWithPriv(t, fx, srv, pass.Prefix)

	// RestoreAll must fail on overlapping keys without touching outsideDir.
	overlapDest := filepath.Join(t.TempDir(), "restore-overlap")
	_, err = mounted.RestoreAll(ctx, overlapDest, space_backup_restore.RestoreOptions{})
	if err == nil || !strings.Contains(err.Error(), "overlapping object keys") {
		t.Fatalf("RestoreAll(overlapping keys) err = %v, want overlapping object keys error", err)
	}
	entries, err := os.ReadDir(outsideDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("outsideDir was written to on overlapping-key restore: %v", entries)
	}

	// Part 2: Pre-existing symlink ancestor inside destDir must be rejected.
	fx2 := newBackupFixture(t)
	ws2 := world.NewEngineWorldState(fx2.engine, true)
	if _, _, err := unixfs_world.FsInit(ctx, ws2, "", "app/data", unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := fx2.engine.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	srv2 := gdrivetest.New(t)
	client2 := newDriveClient(t, srv2, nil)
	pass2 := newPass(t, fx2, client2, newLocal(), "symlink-dest")
	if _, err := pass2.Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	mounted2 := mountWithPriv(t, fx2, srv2, pass2.Prefix)

	// Plant a symlink at destDir/unixfs/app pointing to outsideDir2.
	outsideDir2 := t.TempDir()
	symlinkDest := t.TempDir()
	if err := os.MkdirAll(filepath.Join(symlinkDest, "unixfs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir2, filepath.Join(symlinkDest, "unixfs", "app")); err != nil {
		t.Fatal(err)
	}
	_, err = mounted2.RestoreAll(ctx, symlinkDest, space_backup_restore.RestoreOptions{})
	if err == nil || !strings.Contains(err.Error(), "traverses symlink") {
		t.Fatalf("RestoreAll(pre-existing symlink ancestor) err = %v, want traverses symlink error", err)
	}
	entries2, err := os.ReadDir(outsideDir2)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries2) != 0 {
		t.Fatalf("outsideDir2 was written to through symlink ancestor: %v", entries2)
	}

	// Part 3: Symlink destination root itself must be rejected across all restore methods.
	rootSymlink := filepath.Join(t.TempDir(), "root-link")
	if err := os.Symlink(outsideDir2, rootSymlink); err != nil {
		t.Fatal(err)
	}
	if err := mounted2.RestoreUnixFS(ctx, "app/data", rootSymlink, unixfs_sync.SyncOptions{}); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("RestoreUnixFS(symlink dest) err = %v, want symlink error", err)
	}
	if err := mounted2.RestoreGitRepo(ctx, "app/data", rootSymlink, false); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("RestoreGitRepo(symlink dest) err = %v, want symlink error", err)
	}
	if _, err := mounted2.RestoreAll(ctx, rootSymlink, space_backup_restore.RestoreOptions{}); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("RestoreAll(symlink dest) err = %v, want symlink error", err)
	}
}

// TestRehydrateDropsSkippedSecretQuadsInAllPositions verifies that
// RehydrateSpace drops World graph quads referencing an unrestored (skipped)
// secret in Subject, Object, or Label position while preserving unrelated quads.
func TestRehydrateDropsSkippedSecretQuadsInAllPositions(t *testing.T) {
	// Build a World containing a skipped secret object and a normal UnixFS object.
	ctx := t.Context()
	fx := newBackupFixture(t)
	ws := world.NewEngineWorldState(fx.engine, true)
	const skippedSecretKey = "secrets/skipped"
	const docKey = "files/doc"
	if _, _, err := unixfs_world.FsInit(ctx, ws, "", docKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	obj, err := ws.CreateObject(ctx, skippedSecretKey, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, ws, skippedSecretKey, s4wave_secret.SecretTypeID); err != nil {
		t.Fatal(err)
	}

	// Insert quads placing the skipped secret in Subject, Object, and Label
	// positions, plus one unrelated quad that must survive rehydration.
	predSubj := world.KeyToGraphValue("rel/subj").String()
	predObj := world.KeyToGraphValue("rel/obj").String()
	predLbl := world.KeyToGraphValue("rel/lbl").String()
	predKeep := world.KeyToGraphValue("rel/keep").String()
	quads := []world.GraphQuad{
		world.NewGraphQuadWithKeys(skippedSecretKey, predSubj, docKey, ""),
		world.NewGraphQuadWithKeys(docKey, predObj, skippedSecretKey, ""),
		world.NewGraphQuadWithKeys(docKey, predLbl, docKey, world.KeyToGraphValue(skippedSecretKey).String()),
		world.NewGraphQuadWithKeys(docKey, predKeep, docKey, ""),
	}
	for _, q := range quads {
		if err := ws.SetGraphQuad(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fx.engine.Sync(ctx); err != nil {
		t.Fatal(err)
	}

	// Back up without sealing skippedSecretKey, mount, and verify all 4 quads exist in the backup.
	srv := gdrivetest.New(t)
	client := newDriveClient(t, srv, nil)
	pass := newPass(t, fx, client, newLocal(), "quads-dest")
	if _, err := pass.Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	mounted := mountWithPriv(t, fx, srv, pass.Prefix)
	srcTx, err := mounted.Engine().NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	srcPreds := make(map[string]bool)
	if err := srcTx.IterateGraphQuads(ctx, nil, func(q world.GraphQuad) error {
		srcPreds[q.GetPredicate()] = true
		return nil
	}); err != nil {
		srcTx.Discard()
		t.Fatal(err)
	}
	srcTx.Discard()
	for _, pred := range []string{predSubj, predObj, predLbl, predKeep} {
		if !srcPreds[pred] {
			t.Fatalf("expected predicate %s in mounted backup before rehydration", pred)
		}
	}

	// Rehydrate into a fresh destination engine and inspect all resulting graph quads.
	dstFx := newBackupFixture(t)
	_, err = space_backup_restore.RehydrateSpace(ctx, mounted, space_backup_restore.RehydrateOptions{
		TargetEngine: dstFx.engine,
		RootTypes:    rootTypes(),
	})
	if err != nil {
		t.Fatalf("RehydrateSpace failed: %v", err)
	}
	rtx, err := dstFx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	var sawKeep bool
	if err := rtx.IterateGraphQuads(ctx, nil, func(q world.GraphQuad) error {
		switch q.GetPredicate() {
		case predSubj, predObj, predLbl:
			t.Errorf("dangling skipped-secret quad survived rehydration: %+v", q)
		case predKeep:
			sawKeep = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !sawKeep {
		t.Fatal("expected valid quad <rel/keep> to survive rehydration")
	}
}

// TestRehydrateRequiresTargetSpaceIDWithSecrets verifies that RehydrateSpace
// refuses to rehydrate sealed secrets into an existing TargetEngine when
// TargetSpaceID is empty instead of creating unowned secrets.
func TestRehydrateRequiresTargetSpaceIDWithSecrets(t *testing.T) {
	// Seal a snapshot carrying one Secret entry to a fast PEM recovery key.
	ctx := t.Context()
	fx := newBackupFixture(t)
	srv := gdrivetest.New(t)
	client := newDriveClient(t, srv, nil)
	pass := newPass(t, fx, client, newLocal(), "secret-owner-dest")
	pass.Snapshot.Secrets = []*space_backup.SecretBackupEntry{
		{
			ObjectKey: "secrets/key",
			Payload: &s4wave_secret.SecretPayload{
				Value:       []byte("secret-bytes"),
				ContentType: s4wave_secret.SSHPrivateKeyContentType,
				Version:     1,
			},
		},
	}
	if _, err := pass.Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	mounted := mountWithPriv(t, fx, srv, pass.Prefix)

	// Boot a blank local provider for Bus + SharedObjectProvider and verify
	// TargetEngine with empty TargetSpaceID is rejected explicitly.
	env := startColdStartEnv(ctx, t, filepath.Join(t.TempDir(), "state"))
	defer env.release()
	dstFx := newBackupFixture(t)
	_, err := space_backup_restore.RehydrateSpace(ctx, mounted, space_backup_restore.RehydrateOptions{
		TargetEngine:         dstFx.engine,
		TargetSpaceID:        "",
		Bus:                  env.tb.Bus,
		SharedObjectProvider: env.soProvider,
		RootTypes:            rootTypes(),
	})
	if err == nil || !strings.Contains(err.Error(), "target space id is required") {
		t.Fatalf("RehydrateSpace(TargetEngine + empty TargetSpaceID) err = %v, want target space id is required", err)
	}
}

// TestRehydrateMultiTypeMarkerDoesNotHideConstructor verifies that an object
// carrying both a constructor-bearing type (unixfs/fs-node) and a marker type
// without a constructor (zzz/custom-marker, sorting lexicographically later)
// still re-encrypts cleanly under the destination Space's encryption key.
func TestRehydrateMultiTypeMarkerDoesNotHideConstructor(t *testing.T) {
	// Create a UnixFS object and attach an extra non-constructor marker type quad.
	ctx := t.Context()
	fx := newBackupFixture(t)
	ws := world.NewEngineWorldState(fx.engine, true)
	const taggedKey = "files/tagged"
	if _, _, err := unixfs_world.FsInit(ctx, ws, "", taggedKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	writer, _ := unixfs_world.NewFSCursorWithWriterContext(ctx, fx.le, ws, taggedKey, unixfs_world.FSType_FSType_FS_NODE, "")
	handle, err := unixfs.NewFSHandle(writer)
	if err != nil {
		writer.Release()
		t.Fatal(err)
	}
	initialFiles := fstest.MapFS{
		"hello.txt": &fstest.MapFile{Data: []byte("tagged-content"), Mode: 0o644, ModTime: time.Unix(1700000000, 0)},
	}
	if err := unixfs_sync.SyncFromFS(ctx, handle, initialFiles, unixfs_sync.DeleteMode_DeleteMode_NONE, nil); err != nil {
		handle.Release()
		writer.Release()
		t.Fatal(err)
	}
	handle.Release()
	writer.Release()
	const markerType = "zzz/custom-marker"
	if err := world_types.EnsureTypeExists(ctx, ws, markerType); err != nil {
		t.Fatal(err)
	}
	markerQuad := world.NewGraphQuadWithKeys(taggedKey, world_types.TypePred.String(), world_types.BuildTypeObjectKey(markerType), "")
	if err := ws.SetGraphQuad(ctx, markerQuad); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.engine.Sync(ctx); err != nil {
		t.Fatal(err)
	}

	// Back up, mount, and rehydrate into a destination engine using a DIFFERENT encryption key.
	srv := gdrivetest.New(t)
	client := newDriveClient(t, srv, nil)
	pass := newPass(t, fx, client, newLocal(), "multitype-dest")
	if _, err := pass.Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	mounted := mountWithPriv(t, fx, srv, pass.Prefix)
	dstFx := newBackupFixture(t)
	if _, err := space_backup_restore.RehydrateSpace(ctx, mounted, space_backup_restore.RehydrateOptions{
		TargetEngine: dstFx.engine,
		RootTypes:    rootTypes(),
	}); err != nil {
		t.Fatalf("RehydrateSpace failed: %v", err)
	}

	// Read and mutate files/tagged on dstFx to prove it was re-encrypted under dstFx's key.
	dstWS := world.NewEngineWorldState(dstFx.engine, true)
	dstWriter, _ := unixfs_world.NewFSCursorWithWriterContext(ctx, dstFx.le, dstWS, taggedKey, unixfs_world.FSType_FSType_FS_NODE, "")
	defer dstWriter.Release()
	dstHandle, err := unixfs.NewFSHandle(dstWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer dstHandle.Release()
	outDir := t.TempDir()
	if err := unixfs_sync.SyncWithOptions(ctx, outDir, dstHandle, unixfs_sync.DeleteMode_DeleteMode_NONE, nil, unixfs_sync.SyncOptions{}); err != nil {
		t.Fatalf("reading rehydrated multi-type object failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "tagged-content" {
		t.Fatalf("hello.txt = %q, want tagged-content", got)
	}
	extraFiles := fstest.MapFS{
		"after.txt": &fstest.MapFile{Data: []byte("post-rehydrate-" + ulid.NewULID()), Mode: 0o644, ModTime: time.Unix(1700000001, 0)},
	}
	if err := unixfs_sync.SyncFromFS(ctx, dstHandle, extraFiles, unixfs_sync.DeleteMode_DeleteMode_NONE, nil); err != nil {
		t.Fatalf("writing to rehydrated multi-type object failed: %v", err)
	}
	if _, err := dstFx.engine.Sync(ctx); err != nil {
		t.Fatalf("syncing dstFx after write failed: %v", err)
	}
}
