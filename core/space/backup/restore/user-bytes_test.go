package space_backup_restore_test

import (
	"testing"
	"testing/fstest"
	"time"

	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
)

// TestFileThatLooksLikeARef backs up and restores a small file, which its node
// holds inline, whose content encodes a ref to a block that does not exist.
func TestFileThatLooksLikeARef(t *testing.T) {
	// Write the file.
	ctx := t.Context()
	fx := newBackupFixture(t)
	ref, err := block.BuildBlockRef([]byte("no such block"), nil)
	if err != nil {
		t.Fatal(err)
	}
	field, err := ref.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	content := append([]byte{3<<3 | 2, byte(len(field))}, field...)
	ws := world.NewEngineWorldState(fx.engine, true)
	writer, _ := unixfs_world.NewFSCursorWithWriterContext(ctx, fx.le, ws, fixtureObject, unixfs_world.FSType_FSType_FS_NODE, "")
	defer writer.Release()
	handle, err := unixfs.NewFSHandle(writer)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Release()
	if err := unixfs_sync.SyncFromFS(ctx, handle, fstest.MapFS{
		"export.pb": &fstest.MapFile{Data: content, Mode: 0o644, ModTime: time.Unix(1700000000, 0)},
	}, unixfs_sync.DeleteMode_DeleteMode_NONE, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.engine.Sync(ctx); err != nil {
		t.Fatal(err)
	}

	// The pass publishes, and the restore takes the file as plain content.
	srv := gdrivetest.New(t)
	pass := newPass(t, fx, newDriveClient(t, srv, nil), newLocal(), "user-bytes")
	out, err := pass.Run(ctx, nil)
	if err != nil || out.Published == nil {
		t.Fatalf("pass: %+v, %v", out, err)
	}
	res, err := space_backup_restore.RehydrateSpace(ctx, mountWithPriv(t, fx, srv, pass.Prefix), space_backup_restore.RehydrateOptions{
		TargetEngine: newBackupFixture(t).engine,
		RootTypes:    rootTypes(),
	})
	if err != nil || len(res.UnresolvedRefs) != 0 {
		t.Fatalf("restore: %+v, %v", res, err)
	}
}
