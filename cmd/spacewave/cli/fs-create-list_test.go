//go:build !js

package spacewave_cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	billy_util "github.com/go-git/go-billy/v6/util"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// TestFsCreateAndList verifies creating UnixFS objects, listing them with
// non-UnixFS objects ignored, and writing and reading files inside a newly
// created UnixFS object.
func TestFsCreateAndList(t *testing.T) {
	// Build a fresh World engine.
	ctx := t.Context()
	wtb := world_testbed.MustDefault(t, ctx)

	// Confirm an empty Space lists no UnixFS objects.
	entries, err := listFsObjects(ctx, wtb.Engine)
	if err != nil {
		t.Fatalf("listFsObjects empty: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("listFsObjects empty = %v, want empty", entries)
	}

	// Create an unrelated non-UnixFS object so list filtering is exercised.
	tx, err := wtb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	other, err := tx.CreateObject(ctx, "other/item", nil)
	world.ReleaseObjectState(other)
	if err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, tx, "other/item", "test/other"); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Create two UnixFS objects and reject duplicate or invalid keys.
	if err := createFsObject(ctx, wtb.Engine, "zeta"); err != nil {
		t.Fatalf("createFsObject(zeta): %v", err)
	}
	if err := createFsObject(ctx, wtb.Engine, "alpha"); err != nil {
		t.Fatalf("createFsObject(alpha): %v", err)
	}
	if err := createFsObject(ctx, wtb.Engine, "alpha"); err == nil {
		t.Fatal("duplicate createFsObject(alpha) succeeded, want error")
	}
	if err := createFsObject(ctx, wtb.Engine, "bad/-/key"); err == nil {
		t.Fatal("createFsObject with /-/ succeeded, want error")
	}

	// List the UnixFS objects and check sorted order and type IDs.
	entries, err = listFsObjects(ctx, wtb.Engine)
	if err != nil {
		t.Fatalf("listFsObjects: %v", err)
	}
	want := []typedObjectEntry{
		{key: "alpha", typeID: unixfs_world.FSNodeTypeID},
		{key: "zeta", typeID: unixfs_world.FSNodeTypeID},
	}
	if len(entries) != len(want) || entries[0] != want[0] || entries[1] != want[1] {
		t.Fatalf("listFsObjects = %+v, want %+v", entries, want)
	}

	// Write a file into the created UnixFS object and read it back.
	wtx, err := wtb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	ref := &unixfs_world.UnixfsRef{ObjectKey: "alpha"}
	fs, err := unixfs_world.BuildFSFromUnixfsRef(ctx, nil, wtx, "", ref, false, true, time.Now())
	if err != nil {
		wtx.Discard()
		t.Fatalf("BuildFSFromUnixfsRef(alpha): %v", err)
	}
	if err := billy_util.WriteFile(unixfs_billy.NewBillyFS(ctx, fs, "", time.Now()), "hello.txt", []byte("world"), 0o644); err != nil {
		fs.Release()
		wtx.Discard()
		t.Fatalf("WriteFile(hello.txt): %v", err)
	}
	fs.Release()
	if err := wtx.Commit(ctx); err != nil {
		t.Fatalf("commit file write: %v", err)
	}
	if got := readFsFile(t, ctx, wtb.Engine, "alpha", "hello.txt"); got != "world" {
		t.Fatalf("hello.txt = %q, want %q", got, "world")
	}
}

// TestFsCreateListCommands checks command registration, flags, and list output
// formatting for fs create and fs list.
func TestFsCreateListCommands(t *testing.T) {
	// Verify fs create and fs list are registered on the fs command.
	fsCmd := newFsCommand(nil)
	createCmd := findTestSubcommand(t, fsCmd, "create")
	listCmd := findTestSubcommand(t, fsCmd, "list")
	assertCommandFlags(t, createCmd, "state-path", "socket-path", "space", "session-index")
	assertCommandFlags(t, listCmd, "state-path", "socket-path", "space", "session-index", "output", "json")

	// Verify text, JSON, YAML, and empty formatting.
	var emptyBuf bytes.Buffer
	if err := writeTypedObjectList(&emptyBuf, nil, "no UnixFS objects", "text"); err != nil {
		t.Fatalf("writeTypedObjectList empty: %v", err)
	}
	if got := emptyBuf.String(); got != "no UnixFS objects\n" {
		t.Fatalf("empty text = %q, want %q", got, "no UnixFS objects\n")
	}

	// Verify table and JSON output with entries.
	entries := []typedObjectEntry{
		{key: "alpha", typeID: unixfs_world.FSNodeTypeID},
	}
	var textBuf bytes.Buffer
	if err := writeTypedObjectList(&textBuf, entries, "no UnixFS objects", "text"); err != nil {
		t.Fatalf("writeTypedObjectList text: %v", err)
	}
	if !strings.Contains(textBuf.String(), "KEY") || !strings.Contains(textBuf.String(), "alpha") || !strings.Contains(textBuf.String(), unixfs_world.FSNodeTypeID) {
		t.Fatalf("text output missing expected fields:\n%s", textBuf.String())
	}
	var jsonBuf bytes.Buffer
	if err := writeTypedObjectList(&jsonBuf, entries, "no UnixFS objects", "json"); err != nil {
		t.Fatalf("writeTypedObjectList json: %v", err)
	}
	wantJSON := `[{"key":"alpha","type":"` + unixfs_world.FSNodeTypeID + `"}]` + "\n"
	if got := jsonBuf.String(); got != wantJSON {
		t.Fatalf("json output = %q, want %q", got, wantJSON)
	}
}
