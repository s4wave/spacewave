package unixfs_world_testbed

import (
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
)

// TestWriteBareRootRef checks that one cursor keeps working when its own write
// replaces an object's bare block reference with a full one.
func TestWriteBareRootRef(t *testing.T) {
	// Copy a filesystem's root to an object without its bucket and transform.
	ctx, eng, le := newRefusalTestWorld(t)
	ws := world.NewEngineWorldState(eng, true)
	src, err := world.MustGetObject(ctx, ws, "fs/refusals")
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(src)
	ref, _, err := src.GetRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := ws.CreateObject(ctx, "fs/bare", &bucket.ObjectRef{RootRef: ref.GetRootRef()})
	if err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(obj)

	// Open the copy through one writable cursor.
	cursor, _ := unixfs_world.NewFSCursorWithWriter(ctx, le, ws, "fs/bare", unixfs_world.FSType_FSType_FS_NODE, "")
	root, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Release()

	// Both writes reach the object.
	names := []string{"first", "second"}
	for _, name := range names {
		if err := root.Mknod(ctx, true, []string{name}, unixfs.NewFSCursorNodeType_Dir(), 0o755, time.Unix(1000, 0)); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	if cursor.CheckReleased() {
		t.Fatal("the write released the cursor")
	}
	for _, name := range names {
		child, err := root.Lookup(ctx, name)
		if err != nil {
			t.Fatalf("look up %s: %v", name, err)
		}
		child.Release()
	}
}
