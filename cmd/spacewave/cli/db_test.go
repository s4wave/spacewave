//go:build !js

package spacewave_cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_sql_world "github.com/s4wave/spacewave/sdk/sql/world"
)

// TestDbCreateAndList verifies creating SQL database objects, listing them with
// non-SQL objects ignored, and opening a newly created database with
// NewWorldBackedSql.
func TestDbCreateAndList(t *testing.T) {
	// Build a fresh World engine.
	ctx := t.Context()
	wtb := world_testbed.MustDefault(t, ctx)

	// Confirm an empty Space lists no SQL databases.
	entries, err := listSqlDbObjects(ctx, wtb.Engine)
	if err != nil {
		t.Fatalf("listSqlDbObjects empty: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("listSqlDbObjects empty = %v, want empty", entries)
	}

	// Create an unrelated UnixFS object so list filtering is exercised.
	if err := createFsObject(ctx, wtb.Engine, "files"); err != nil {
		t.Fatalf("createFsObject(files): %v", err)
	}

	// Create two SQL database objects and reject duplicate or invalid keys.
	if err := createSqlDbObject(ctx, wtb.Engine, "db/zeta"); err != nil {
		t.Fatalf("createSqlDbObject(db/zeta): %v", err)
	}
	if err := createSqlDbObject(ctx, wtb.Engine, "db/alpha"); err != nil {
		t.Fatalf("createSqlDbObject(db/alpha): %v", err)
	}
	if err := createSqlDbObject(ctx, wtb.Engine, "db/alpha"); err == nil {
		t.Fatal("duplicate createSqlDbObject(db/alpha) succeeded, want error")
	}
	if err := createSqlDbObject(ctx, wtb.Engine, "bad/-/key"); err == nil {
		t.Fatal("createSqlDbObject with /-/ succeeded, want error")
	}

	// List the SQL database objects and check sorted order and type IDs.
	entries, err = listSqlDbObjects(ctx, wtb.Engine)
	if err != nil {
		t.Fatalf("listSqlDbObjects: %v", err)
	}
	want := []typedObjectEntry{
		{key: "db/alpha", typeID: s4wave_sql_world.SqlDbTypeID},
		{key: "db/zeta", typeID: s4wave_sql_world.SqlDbTypeID},
	}
	if len(entries) != len(want) || entries[0] != want[0] || entries[1] != want[1] {
		t.Fatalf("listSqlDbObjects = %+v, want %+v", entries, want)
	}

	// Verify the created database opens as a WorldBackedSql store and checks type.
	rtx, err := wtb.Engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	if err := world_types.CheckObjectType(ctx, rtx, "db/alpha", s4wave_sql_world.SqlDbTypeID); err != nil {
		t.Fatalf("CheckObjectType(db/alpha): %v", err)
	}
	store, err := s4wave_sql_world.NewWorldBackedSql(ctx, world.NewEngineWorldState(wtb.Engine, true), "db/alpha")
	if err != nil {
		t.Fatalf("NewWorldBackedSql(db/alpha): %v", err)
	}
	store.Close()
}

// TestDbCommandRegistration verifies that the top-level db command is
// registered in NewCliCommands with create and list subcommands and expected
// flags.
func TestDbCommandRegistration(t *testing.T) {
	// Find the top-level db command in NewCliCommands.
	var dbCmdFound bool
	for _, cmd := range NewCliCommands(nil, nil, nil, nil, nil, nil) {
		if cmd.Name != "db" {
			continue
		}
		dbCmdFound = true
		createCmd := findTestSubcommand(t, cmd, "create")
		listCmd := findTestSubcommand(t, cmd, "list")
		assertCommandFlags(t, createCmd, "state-path", "socket-path", "space", "session-index")
		assertCommandFlags(t, listCmd, "state-path", "socket-path", "space", "session-index", "output", "json")
	}
	if !dbCmdFound {
		t.Fatal("top-level db command missing from NewCliCommands")
	}

	// Verify JSON formatting for SQL database entries.
	entries := []typedObjectEntry{
		{key: "db/alpha", typeID: s4wave_sql_world.SqlDbTypeID},
	}
	var jsonBuf bytes.Buffer
	if err := writeTypedObjectList(&jsonBuf, entries, "no SQL databases", "json"); err != nil {
		t.Fatalf("writeTypedObjectList json: %v", err)
	}
	if !strings.Contains(jsonBuf.String(), `"db/alpha"`) || !strings.Contains(jsonBuf.String(), `"sql/db"`) {
		t.Fatalf("json output = %q", jsonBuf.String())
	}
}
