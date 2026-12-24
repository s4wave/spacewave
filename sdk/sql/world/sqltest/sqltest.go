// Package sqltest holds the fixtures that tests of World SQL objects share.
package sqltest

import (
	"context"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	hydra_sql "github.com/s4wave/spacewave/db/sql"
	sql_mysql "github.com/s4wave/spacewave/db/sql/mysql"
	sql_rpc "github.com/s4wave/spacewave/db/sql/rpc"
	sql_rpc_client "github.com/s4wave/spacewave/db/sql/rpc/client"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_sql_world "github.com/s4wave/spacewave/sdk/sql/world"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// CreateDb creates a SQL database object with an empty MySQL root.
func CreateDb(t testing.TB, ctx context.Context, ws world.WorldState, objectKey string) {
	// Create the object.
	t.Helper()
	created, _, err := world.CreateWorldObject(ctx, ws, objectKey, func(bcs *block.Cursor) error {
		bcs.SetBlock(sql_mysql.NewRootBlock(), true)
		return nil
	})
	world.ReleaseObjectState(created)
	if err != nil {
		t.Fatalf("CreateWorldObject(%s): %v", objectKey, err)
	}

	// Give it the database type.
	if err := world_types.SetObjectType(ctx, ws, objectKey, s4wave_sql_world.SqlDbTypeID); err != nil {
		t.Fatalf("SetObjectType(%s): %v", objectKey, err)
	}
}

// SeedDb creates the database alpha in the object at objectKey, through its SQL
// service, and runs queries on it in one transaction.
func SeedDb(t testing.TB, ctx context.Context, tb *testbed.Testbed, objectKey string, queries ...string) {
	// Open the object's SQL service.
	t.Helper()
	inv, cleanup, err := s4wave_sql_world.SqlDbFactory(ctx, logrus.NewEntry(logrus.New()), tb.Bus, tb.Engine, tb.WorldState, objectKey)
	if err != nil {
		t.Fatalf("SqlDbFactory: %v", err)
	}
	defer cleanup()
	store := sql_rpc_client.NewStore(sql_rpc.NewSRPCSqlClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(inv)))))

	// Create the database.
	rootTx := OpenTx(t, ctx, store, true, "")
	Exec(t, ctx, rootTx, "CREATE DATABASE alpha")
	Commit(t, ctx, rootTx)

	// Fill it.
	writeTx := OpenTx(t, ctx, store, true, "/alpha")
	for _, query := range queries {
		Exec(t, ctx, writeTx, query)
	}
	Commit(t, ctx, writeTx)
}

// OpenTx opens a transaction of the database dsn names in store.
func OpenTx(t testing.TB, ctx context.Context, store hydra_sql.SqlStore, write bool, dsn string) hydra_sql.SqlTransaction {
	t.Helper()
	tx, err := store.NewSqlTransaction(ctx, write, dsn)
	if err != nil {
		t.Fatalf("NewSqlTransaction(write=%v, dsn=%q): %v", write, dsn, err)
	}
	return tx
}

// Exec runs query in tx, and discards tx when it fails.
func Exec(t testing.TB, ctx context.Context, tx hydra_sql.SqlTransaction, query string) {
	t.Helper()
	ops, err := tx.GetSqlOps(ctx)
	if err != nil {
		tx.Discard()
		t.Fatalf("GetSqlOps: %v", err)
	}
	if _, err := ops.ExecContext(ctx, query, nil); err != nil {
		tx.Discard()
		t.Fatalf("%s: %v", query, err)
	}
}

// Commit commits tx.
func Commit(t testing.TB, ctx context.Context, tx hydra_sql.SqlTransaction) {
	t.Helper()
	if err := tx.Commit(ctx); err != nil {
		tx.Discard()
		t.Fatalf("Commit: %v", err)
	}
}

// SingleString returns the only value of batches, a string or blob.
func SingleString(t testing.TB, batches []*hydra_sql.RowBatch) string {
	t.Helper()
	switch value := singleValue(t, batches).GetValue().(type) {
	case *hydra_sql.SqlValue_StrValue:
		return value.StrValue
	case *hydra_sql.SqlValue_BlobValue:
		return string(value.BlobValue)
	default:
		t.Fatalf("value = %#v, want string or blob", value)
		return ""
	}
}

// SingleInt returns the only value of batches, an integer.
func SingleInt(t testing.TB, batches []*hydra_sql.RowBatch) int64 {
	t.Helper()
	value, ok := singleValue(t, batches).GetValue().(*hydra_sql.SqlValue_IntValue)
	if !ok {
		t.Fatal("value is not an integer")
	}
	return value.IntValue
}

// singleValue returns the only value of batches: one batch, row and column.
func singleValue(t testing.TB, batches []*hydra_sql.RowBatch) *hydra_sql.SqlValue {
	t.Helper()
	if len(batches) != 1 || len(batches[0].GetRows()) != 1 || len(batches[0].GetRows()[0].GetValues()) != 1 {
		t.Fatalf("row batches = %v, want one value", batches)
	}
	return batches[0].GetRows()[0].GetValues()[0]
}

// AssertQuad requires exactly one graph quad between two objects.
func AssertQuad(t testing.TB, ctx context.Context, ws world.WorldState, subject, predicate, object string) {
	t.Helper()
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(subject, predicate, object, ""), 0)
	if err != nil {
		t.Fatalf("LookupGraphQuads(%s, %s, %s): %v", subject, predicate, object, err)
	}
	if len(quads) != 1 {
		t.Fatalf("LookupGraphQuads(%s, %s, %s) returned %d quads, want 1", subject, predicate, object, len(quads))
	}
}
