package mysql

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	sqle "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestOrderedReadsStopEarly reads the first rows of an order through an index
// without reading the rest of the table.
func TestOrderedReadsStopEarly(t *testing.T) {
	// Each query returns ten rows. want is the first column of the first row in
	// a table of n rows.
	queries := []struct {
		query string
		want  func(n int) int64
	}{
		{"SELECT id FROM runs ORDER BY id LIMIT 10", func(int) int64 { return 0 }},
		{"SELECT id FROM runs ORDER BY id DESC LIMIT 10", func(n int) int64 { return int64(n - 1) }},
		{"SELECT id FROM runs ORDER BY took LIMIT 10", func(n int) int64 { return int64(n - 1) }},
		{"SELECT id FROM runs ORDER BY took DESC LIMIT 10", func(int) int64 { return 0 }},
		{"SELECT id FROM runs WHERE course = 3 ORDER BY took LIMIT 10", func(n int) int64 { return int64(n - 2) }},
		{"SELECT id FROM runs WHERE course = 3 ORDER BY took DESC LIMIT 10", func(int) int64 { return 3 }},
		{"SELECT id FROM runs WHERE id >= 100 ORDER BY id LIMIT 10", func(int) int64 { return 100 }},
	}

	// Count each query's distinct blocks at two table sizes.
	const small, large = 1000, 16000
	reads := make(map[string]int)
	for _, n := range []int{small, large} {
		database := storeRuns(t, n)
		for _, q := range queries {
			// Open a transaction that has read nothing.
			log := block.NewAccessLogger()
			ctx := sql.NewContext(block.WithAccessLogger(t.Context(), log))
			ctx.SetCurrentDatabase("probe")
			tx, err := database.NewMysqlTransaction(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			provider, err := tx.BuildDatabaseProvider(ctx)
			if err != nil {
				t.Fatal(err)
			}

			// Read the first rows and compare the first.
			engine := sqle.NewDefault(provider)
			rows, err := queryIndexTest(engineContext(ctx, engine), engine, q.query)
			tx.Discard()
			if err != nil {
				t.Fatalf("%s: %v", q.query, err)
			}
			if len(rows) != 10 || rows[0][0] != q.want(n) {
				t.Errorf("%s: %d rows from %v, want 10 from %d", q.query, len(rows), rows[0], q.want(n))
			}

			// Allow the larger table one more level in each of the two trees, and
			// one more leaf of each where the ten rows straddle two.
			seen := make(map[string]struct{})
			for _, access := range log.Snapshot().GetAccesses() {
				seen[access.GetRef().MarshalString()] = struct{}{}
			}
			if n == small {
				reads[q.query] = len(seen)
			} else if len(seen) > reads[q.query]+4 {
				t.Errorf("%s: read %d blocks of %d rows and %d of %d", q.query, reads[q.query], small, len(seen), large)
			}
			t.Logf("%s: %d blocks at %d rows", q.query, len(seen), n)
		}
	}
}

// storeRuns commits a page table of n runs over five courses, whose times fall
// as their ids rise.
func storeRuns(t *testing.T, n int) *Mysql {
	// Open a private store and its engine.
	t.Helper()
	ctx := sql.NewContext(t.Context())
	ctx.SetCurrentDatabase("probe")
	database := NewMysql(&indexTestRoot{store: block_mock.NewMockStore(0)}, nil, WithTableFormat(TableFormat_TABLE_FORMAT_PAGES))
	tx, err := database.NewMysqlTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if _, err := tx.OpenDatabase(ctx, "probe", true); err != nil {
		t.Fatal(err)
	}
	provider, err := tx.BuildDatabaseProvider(ctx)
	if err != nil {
		t.Fatal(err)
	}
	engine := sqle.NewDefault(provider)
	ctx = engineContext(ctx, engine)

	// Insert the rows in batches.
	statements := []string{"CREATE TABLE runs (id BIGINT PRIMARY KEY, course BIGINT NOT NULL, took BIGINT NOT NULL, KEY by_took (took), KEY by_course (course, took))"}
	for start := 0; start < n; start += 1000 {
		values := make([]string, 0, 1000)
		for id := start; id < min(n, start+1000); id++ {
			values = append(values, fmt.Sprintf("(%d, %d, %d)", id, id%5, n-id))
		}
		statements = append(statements, "INSERT INTO runs VALUES "+strings.Join(values, ", "))
	}
	for _, statement := range statements {
		if _, err := queryIndexTest(ctx, engine, statement); err != nil {
			t.Fatal(err)
		}
	}

	// Commit them for the caller's transactions.
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return database
}

// TestWritesWhileReadingIndex changes rows through the index that finds them.
// Each row changes once, though its new key is ahead of the read.
func TestWritesWhileReadingIndex(t *testing.T) { inTableFormats(t, testWritesWhileReadingIndex) }

// testWritesWhileReadingIndex runs TestWritesWhileReadingIndex on tables stored
// in format.
func testWritesWhileReadingIndex(t *testing.T, format TableFormat) {
	// Store rows with consecutive scores.
	ctx := t.Context()
	_, db := newMysqlTestDB(t, ctx, format, "probe")
	defer db.Close()
	rows := make([]string, 300)
	for id := range rows {
		rows[id] = fmt.Sprintf("(%d, %d)", id, id)
	}
	execMysqlStatements(t, ctx, db,
		"CREATE TABLE scores (id BIGINT PRIMARY KEY, score BIGINT NOT NULL, KEY by_score (score))",
		"INSERT INTO scores VALUES "+strings.Join(rows, ", "),
	)

	// Move rows ahead in the secondary index and in the primary key.
	execMysqlStatements(t, ctx, db,
		"UPDATE scores SET score = score + 7 WHERE score >= 100",
		"UPDATE scores SET id = id + 1000 WHERE id >= 200",
		"DELETE FROM scores WHERE score < 50",
	)
	want := make([]string, 0, len(rows))
	for id := 50; id < len(rows); id++ {
		score := id
		if id >= 100 {
			score += 7
		}
		stored := id
		if id >= 200 {
			stored += 1000
		}
		want = append(want, strconv.Itoa(stored)+":"+strconv.Itoa(score))
	}

	// Both indexes hold the changed rows, in order.
	for _, order := range []string{"id", "score"} {
		got := queryStrings(t, ctx, db, "SELECT CONCAT(id, ':', score) FROM scores ORDER BY "+order)
		if !slices.Equal(got, want) {
			t.Errorf("by %s: %v, want %v", order, got, want)
		}
	}
}
