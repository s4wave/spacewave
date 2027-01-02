package sqlite_rpc

import (
	"context"
	"database/sql"
	"slices"
	"testing"

	sql_sqlite_wasm_rpc "github.com/s4wave/spacewave/db/sql/sqlite-wasm/rpc"
)

// lateBridge runs the first BEGIN and then reports that the call was canceled.
type lateBridge struct {
	sql_sqlite_wasm_rpc.SRPCSqliteBridgeClient
	// cancel cancels the first BEGIN.
	cancel context.CancelFunc
	// statements are the statements run, in order.
	statements []string
}

// OpenDb opens the one database.
func (b *lateBridge) OpenDb(context.Context, *sql_sqlite_wasm_rpc.OpenDbRequest) (*sql_sqlite_wasm_rpc.OpenDbResponse, error) {
	return &sql_sqlite_wasm_rpc.OpenDbResponse{DbId: 1}, nil
}

// CloseDb closes the one database.
func (b *lateBridge) CloseDb(context.Context, *sql_sqlite_wasm_rpc.CloseDbRequest) (*sql_sqlite_wasm_rpc.CloseDbResponse, error) {
	return &sql_sqlite_wasm_rpc.CloseDbResponse{}, nil
}

// Exec records a statement.
func (b *lateBridge) Exec(ctx context.Context, req *sql_sqlite_wasm_rpc.ExecRequest) (*sql_sqlite_wasm_rpc.ExecResponse, error) {
	b.statements = append(b.statements, req.GetSql())
	if len(b.statements) == 1 {
		b.cancel()
	}
	return &sql_sqlite_wasm_rpc.ExecResponse{}, ctx.Err()
}

// TestCanceledBeginLeavesNoTransaction checks that a BEGIN canceled after it ran
// does not leave the pooled connection inside a transaction.
func TestCanceledBeginLeavesNoTransaction(t *testing.T) {
	// Cancel the first transaction while its BEGIN returns.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	bridge := &lateBridge{cancel: cancel}
	db := sql.OpenDB(NewConnector(bridge, "test.db"))
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.BeginTx(ctx, nil); err == nil {
		t.Fatal("canceled begin succeeded")
	}

	// The next transaction on the connection starts after a rollback.
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	want := []string{"BEGIN IMMEDIATE", "ROLLBACK", "BEGIN IMMEDIATE", "COMMIT"}
	if !slices.Equal(bridge.statements, want) {
		t.Fatalf("statements = %q, want %q", bridge.statements, want)
	}
}
