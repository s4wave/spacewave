package mysql

import (
	"context"
	"database/sql/driver"
	"io"
	"sync"
	"testing"

	gdriver "github.com/dolthub/go-mysql-server/driver"
	"github.com/dolthub/go-mysql-server/sql"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestParseDSN verifies database name extraction and invalid DSN errors.
func TestParseDSN(t *testing.T) {
	// Exercise empty, plain slash, parameterized, escaped, and invalid DSNs.
	cases := []struct {
		name    string
		dsn     string
		want    string
		wantErr bool
	}{
		{name: "empty", dsn: "", want: ""},
		{name: "root_slash", dsn: "/", want: ""},
		{name: "simple_db", dsn: "/probe", want: "probe"},
		{name: "hyphen_and_underscore", dsn: "/my-db_1", want: "my-db_1"},
		{name: "escaped_space", dsn: "/my%20db", want: "my db"},
		{name: "with_params", dsn: "/probe?parseTime=true", want: "probe"},
		{name: "full_tcp_dsn", dsn: "user:pass@tcp(127.0.0.1:3306)/probe?parseTime=true", want: "probe"},
		{name: "slash_in_password", dsn: "user:p/w@tcp(127.0.0.1:3306)/probe", want: "probe"},
		{name: "missing_slash", dsn: "probe", wantErr: true},
		{name: "bad_percent_escape", dsn: "/bad%zz", wantErr: true},
		{name: "bad_bool_param", dsn: "/probe?allowAllFiles=notabool", wantErr: true},
	}

	// Verify each DSN produces the expected database name or parse error.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseDSN(tc.dsn)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseDSN(%q) returned %q, want error", tc.dsn, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDSN(%q) unexpected error: %v", tc.dsn, err)
			}
			if got != tc.want {
				t.Fatalf("parseDSN(%q) = %q, want %q", tc.dsn, got, tc.want)
			}
		})
	}
}

// TestDriverProviderInitialDatabaseAndUse checks that the DSN selects the
// initial database once per connection without overwriting a subsequent USE.
func TestDriverProviderInitialDatabaseAndUse(t *testing.T) {
	// Open a writable transaction with two databases.
	ctx := t.Context()
	tx := newDriverTestTx(t, ctx, "db1", "db2")
	defer tx.Discard()

	// Verify initial database selection and USE persistence for plain and full DSNs.
	dsns := []string{
		"/db1",
		"user:pass@tcp(127.0.0.1:3306)/db1?parseTime=true",
	}
	for _, dsn := range dsns {
		t.Run(dsn, func(t *testing.T) {
			// Open a standalone connection targeting db1.
			conn, err := NewSqlConn(ctx, tx, dsn)
			if err != nil {
				t.Fatalf("NewSqlConn(%q): %v", dsn, err)
			}
			defer conn.Close()

			// Confirm the connection starts on db1.
			if got := querySingleString(t, ctx, conn, "SELECT DATABASE()"); got != "db1" {
				t.Fatalf("initial DATABASE() = %q, want db1", got)
			}

			// Switch databases with USE and confirm subsequent statements stay on db2.
			if _, err := conn.ExecContext(ctx, "USE db2", nil); err != nil {
				t.Fatalf("USE db2: %v", err)
			}
			if got := querySingleString(t, ctx, conn, "SELECT DATABASE()"); got != "db2" {
				t.Fatalf("DATABASE() after USE db2 = %q, want db2", got)
			}
		})
	}
}

// TestDriverProviderSharedSessionPreservesDatabase checks that connections
// reusing a protocol session via WithSession keep that session's database.
func TestDriverProviderSharedSessionPreservesDatabase(t *testing.T) {
	// Open a transaction with two databases and a preconfigured shared session.
	ctx := t.Context()
	tx := newDriverTestTx(t, ctx, "db1", "db2")
	defer tx.Discard()
	shared := sql.NewBaseSessionWithVariables(tx.engine.Variables())
	shared.SetCurrentDatabase("db2")

	// Connect with a DSN naming db1 while carrying the shared session on db2.
	conn, err := NewSqlConn(WithSession(ctx, shared), tx, "/db1")
	if err != nil {
		t.Fatalf("NewSqlConn with shared session: %v", err)
	}
	defer conn.Close()

	// Verify the shared session keeps db2 instead of being overwritten by the DSN.
	if got := querySingleString(t, ctx, conn, "SELECT DATABASE()"); got != "db2" {
		t.Fatalf("DATABASE() on shared session = %q, want db2", got)
	}
}

// TestDriverProviderInvalidDSN checks that malformed DSNs fail at connector creation.
func TestDriverProviderInvalidDSN(t *testing.T) {
	// Open a transaction to back the driver provider.
	ctx := t.Context()
	tx := newDriverTestTx(t, ctx, "db1")
	defer tx.Discard()

	// Confirm malformed DSNs fail immediately in NewSqlConnector and NewSqlConn.
	for _, bad := range []string{"no-slash", "/bad%zz", "/db1?allowAllFiles=notabool"} {
		if _, err := NewSqlConnector(ctx, tx, bad); err == nil {
			t.Fatalf("NewSqlConnector(%q) succeeded, want error", bad)
		}
		if _, err := NewSqlConn(ctx, tx, bad); err == nil {
			t.Fatalf("NewSqlConn(%q) succeeded, want error", bad)
		}
	}
}

// TestDriverProviderMultiDSNCache verifies that one DriverProvider can serve
// multiple DSNs and repeated Connect calls without cross-talk.
func TestDriverProviderMultiDSNCache(t *testing.T) {
	// Build a single driver shared across connectors with distinct DSNs.
	ctx := t.Context()
	tx := newDriverTestTx(t, ctx, "db1", "db2")
	defer tx.Discard()
	drv := NewSqlDriver(ctx, tx, nil)

	// Open connectors for empty, plain, and full DSNs on the same provider.
	cases := []struct {
		dsn    string
		wantDB string
	}{
		{dsn: "", wantDB: ""},
		{dsn: "/db1", wantDB: "db1"},
		{dsn: "/db2", wantDB: "db2"},
		{dsn: "user:pass@tcp(127.0.0.1:3306)/db1?parseTime=true", wantDB: "db1"},
	}

	// Connect twice per connector and verify each connection's selected database.
	for _, tc := range cases {
		connector, err := drv.OpenConnector(tc.dsn)
		if err != nil {
			t.Fatalf("OpenConnector(%q): %v", tc.dsn, err)
		}
		for range 2 {
			raw, err := connector.Connect(ctx)
			if err != nil {
				t.Fatalf("Connect(%q): %v", tc.dsn, err)
			}
			gconn := raw.(*gdriver.Conn)
			if got := gconn.Session().GetCurrentDatabase(); got != tc.wantDB {
				t.Fatalf("Connect(%q) current database = %q, want %q", tc.dsn, got, tc.wantDB)
			}
		}
	}
}

// TestDriverProviderConcurrentRace exercises concurrent Resolve, Connect, and
// NewContext calls on a shared DriverProvider under the race detector.
func TestDriverProviderConcurrentRace(t *testing.T) {
	// Prepare a transaction and shared driver provider for concurrent workers.
	ctx := t.Context()
	tx := newDriverTestTx(t, ctx, "db1", "db2")
	defer tx.Discard()
	provider := NewDriverProvider(ctx, tx)
	drv := gdriver.New(provider, &gdriver.Options{Engine: tx.engine})

	// Run concurrent workers resolving, connecting, and building SQL contexts.
	dsns := []string{
		"",
		"/db1",
		"/db2",
		"user:pass@tcp(127.0.0.1:3306)/db1?parseTime=true",
		"user:pass@tcp(127.0.0.1:3306)/db2?parseTime=true",
	}
	wantDB := []string{"", "db1", "db2", "db1", "db2"}
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for worker := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := range 40 {
				idx := (worker + round) % len(dsns)
				connector, err := drv.OpenConnector(dsns[idx])
				if err != nil {
					errCh <- err
					return
				}
				raw, err := connector.Connect(ctx)
				if err != nil {
					errCh <- err
					return
				}
				gconn := raw.(*gdriver.Conn)
				if got := gconn.Session().GetCurrentDatabase(); got != wantDB[idx] {
					errCh <- ErrUnexpectedType
					return
				}
				bgCtx, err := provider.NewContext(context.Background(), gconn, sql.WithSession(gconn.Session()))
				if err != nil {
					errCh <- err
					return
				}
				if got, ok := bgCtx.Value(transactionContextKey{}).(*Tx); !ok || got != tx {
					errCh <- ErrUnexpectedType
					return
				}
				reqCtx, err := provider.NewContext(ctx, gconn, sql.WithSession(gconn.Session()))
				if err != nil {
					errCh <- err
					return
				}
				if got, ok := reqCtx.Value(transactionContextKey{}).(*Tx); !ok || got != tx {
					errCh <- ErrUnexpectedType
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)

	// Fail if any worker observed an error or mismatched state.
	for err := range errCh {
		t.Fatalf("concurrent driver provider operation failed: %v", err)
	}
}

// BenchmarkDriverProviderNewContext measures per-statement SQL context setup.
func BenchmarkDriverProviderNewContext(b *testing.B) {
	// Open a writable transaction backing the benchmark connections.
	ctx := b.Context()
	tx := newDriverTestTx(b, ctx, "app")
	defer tx.Discard()

	// Benchmark plain and full DSNs with both background and cancelable contexts.
	cases := []struct {
		name  string
		dsn   string
		useBG bool
	}{
		{name: "simple_dsn_bg", dsn: "/app", useBG: true},
		{name: "simple_dsn_ctx", dsn: "/app", useBG: false},
		{name: "full_dsn_bg", dsn: "user:pass@tcp(127.0.0.1:3306)/app?parseTime=true", useBG: true},
		{name: "full_dsn_ctx", dsn: "user:pass@tcp(127.0.0.1:3306)/app?parseTime=true", useBG: false},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			provider := NewDriverProvider(ctx, tx)
			drv := gdriver.New(provider, &gdriver.Options{Engine: tx.engine})
			connector, err := drv.OpenConnector(tc.dsn)
			if err != nil {
				b.Fatal(err)
			}
			raw, err := connector.Connect(ctx)
			if err != nil {
				b.Fatal(err)
			}
			gconn := raw.(*gdriver.Conn)
			sessOpt := sql.WithSession(gconn.Session())
			queryOpt := sql.WithQuery("SELECT id FROM items WHERE id = ?")
			callCtx := ctx
			if tc.useBG {
				callCtx = context.Background()
			}
			b.ReportAllocs()
			for b.Loop() {
				sctx, err := provider.NewContext(callCtx, gconn, sessOpt, queryOpt)
				if err != nil {
					b.Fatal(err)
				}
				if sctx == nil {
					b.Fatal("nil sql context")
				}
			}
		})
	}
}

// BenchmarkDriverProviderConnect measures repeated Connect calls on one connector.
func BenchmarkDriverProviderConnect(b *testing.B) {
	// Open a transaction and a reusable shared session for the benchmark cases.
	ctx := b.Context()
	tx := newDriverTestTx(b, ctx, "app")
	defer tx.Discard()
	shared := sql.NewBaseSessionWithVariables(tx.engine.Variables())
	shared.SetCurrentDatabase("app")

	// Benchmark standalone plain, standalone full, and shared-session connects.
	cases := []struct {
		name    string
		dsn     string
		connCtx context.Context
	}{
		{name: "simple_dsn", dsn: "/app", connCtx: ctx},
		{name: "full_dsn", dsn: "user:pass@tcp(127.0.0.1:3306)/app?parseTime=true", connCtx: ctx},
		{name: "shared_session", dsn: "/app", connCtx: WithSession(ctx, shared)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			connector, err := NewSqlConnector(tc.connCtx, tx, tc.dsn)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				cn, err := connector.Connect(tc.connCtx)
				if err != nil {
					b.Fatal(err)
				}
				_ = cn.Close()
			}
		})
	}
}

// BenchmarkNewSqlConn measures full per-transaction connection setup in db.go.
func BenchmarkNewSqlConn(b *testing.B) {
	// Open a transaction and a shared session for connection setup benchmarks.
	ctx := b.Context()
	tx := newDriverTestTx(b, ctx, "app")
	defer tx.Discard()
	shared := sql.NewBaseSessionWithVariables(tx.engine.Variables())
	shared.SetCurrentDatabase("app")

	// Benchmark NewSqlConn for plain, full, and shared-session configurations.
	cases := []struct {
		name    string
		dsn     string
		connCtx context.Context
	}{
		{name: "simple_dsn", dsn: "/app", connCtx: ctx},
		{name: "full_dsn", dsn: "user:pass@tcp(127.0.0.1:3306)/app?parseTime=true", connCtx: ctx},
		{name: "shared_session", dsn: "/app", connCtx: WithSession(ctx, shared)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				conn, err := NewSqlConn(tc.connCtx, tx, tc.dsn)
				if err != nil {
					b.Fatal(err)
				}
				_ = conn.Close()
			}
		})
	}
}

// BenchmarkDirectQuerySetup measures end-to-end direct point SELECT execution.
func BenchmarkDirectQuerySetup(b *testing.B) {
	// Create a one-row table in the benchmark database.
	ctx := b.Context()
	tx := newDriverTestTx(b, ctx, "app")
	defer tx.Discard()
	setupConn, err := NewSqlConn(ctx, tx, "/app")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := setupConn.ExecContext(ctx, "CREATE TABLE items (id BIGINT PRIMARY KEY, name VARCHAR(64))", nil); err != nil {
		b.Fatal(err)
	}
	if _, err := setupConn.ExecContext(ctx, "INSERT INTO items (id, name) VALUES (1, 'alpha')", nil); err != nil {
		b.Fatal(err)
	}
	_ = setupConn.Close()

	// Benchmark direct QueryContext with plain and full DSNs.
	cases := []struct {
		name string
		dsn  string
	}{
		{name: "simple_dsn", dsn: "/app"},
		{name: "full_dsn", dsn: "user:pass@tcp(127.0.0.1:3306)/app?parseTime=true"},
	}
	args := []driver.NamedValue{{Ordinal: 1, Value: int64(1)}}
	row := make([]driver.Value, 1)
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			conn, err := NewSqlConn(ctx, tx, tc.dsn)
			if err != nil {
				b.Fatal(err)
			}
			defer conn.Close()
			b.ReportAllocs()
			for b.Loop() {
				rows, err := conn.QueryContext(ctx, "SELECT name FROM items WHERE id = ?", args)
				if err != nil {
					b.Fatal(err)
				}
				if err := rows.Next(row); err != nil {
					b.Fatal(err)
				}
				if err := rows.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// newDriverTestTx opens an in-memory writable transaction with the named databases.
func newDriverTestTx(tb testing.TB, ctx context.Context, dbNames ...string) *Tx {
	tb.Helper()

	// Construct an in-memory store and open a writable SQL transaction.
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	tb.Cleanup(func() { _ = database.Close() })
	tx, err := database.NewMysqlTransaction(ctx, true)
	if err != nil {
		tb.Fatal(err)
	}

	// Create each requested database in the transaction catalog.
	for _, name := range dbNames {
		if _, err := tx.OpenDatabase(ctx, name, true); err != nil {
			tx.Discard()
			tb.Fatal(err)
		}
	}
	return tx
}

// querySingleString runs a query returning one string column and returns its value.
func querySingleString(t *testing.T, ctx context.Context, conn SqlConn, query string) string {
	t.Helper()

	// Execute the query and ensure its row iterator closes on return.
	rows, err := conn.QueryContext(ctx, query, nil)
	if err != nil {
		t.Fatalf("QueryContext(%q): %v", query, err)
	}
	defer rows.Close()

	// Read the single expected row and verify the iterator reaches EOF next.
	vals := make([]driver.Value, 1)
	if err := rows.Next(vals); err != nil {
		t.Fatalf("Next(%q): %v", query, err)
	}
	if err := rows.Next(make([]driver.Value, 1)); err != io.EOF {
		t.Fatalf("expected EOF after single row for %q, got %v", query, err)
	}

	// Convert the single column value to a string.
	if vals[0] == nil {
		return ""
	}
	s, ok := vals[0].(string)
	if !ok {
		t.Fatalf("row[0] for %q has type %T, want string", query, vals[0])
	}
	return s
}
