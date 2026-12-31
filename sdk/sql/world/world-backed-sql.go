package s4wave_sql_world

import (
	"context"
	"database/sql/driver"
	"iter"
	"sync"

	"github.com/aperturerobotics/util/csync"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	hydra_sql "github.com/s4wave/spacewave/db/sql"
	sql_driver "github.com/s4wave/spacewave/db/sql/driver"
	sql_mysql "github.com/s4wave/spacewave/db/sql/mysql"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
)

// WorldBackedSql commits SQL roots through world operations.
type WorldBackedSql struct {
	// inner is the SQL database at the object root.
	inner *sql_mysql.Mysql
	// ws publishes committed roots.
	ws world.WorldState
	// key is the world object key.
	key string
	// stage owns the database's writes until the World references them. txMtx
	// protects it.
	stage world.WorldStage
	// worldRoot is the object root the World last gave the database. txMtx
	// protects it.
	worldRoot *bucket.ObjectRef
	// mtx guards tx, admitted and closed.
	mtx sync.Mutex
	// txMtx orders new transactions with pending World publication.
	txMtx csync.Mutex
	// failure prevents serving a private SQL root after uncertain publication.
	// txMtx protects failure. The owner reopens the store from World to
	// recover.
	failure error
	// tx is the open write transaction, if any.
	tx *worldBackedSqlTx
	// admitted is set while a holder of txMtx uses the database and stage.
	admitted bool
	// closed refuses new holders of txMtx once Close ran. The admitted holder
	// releases the stage when it leaves.
	closed bool
}

// admit takes txMtx to use the database and stage, and returns the release that
// gives them up. It returns ErrClosed once the database closed.
func (s *WorldBackedSql) admit(ctx context.Context) (func(), error) {
	// Wait for the current holder.
	release, err := s.txMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}

	// Refuse a closed database, whose stage is gone.
	s.mtx.Lock()
	closed := s.closed
	s.admitted = !closed
	s.mtx.Unlock()
	if closed {
		release()
		return nil, ErrClosed
	}

	// Give up the hold, releasing what a Close left to it, before the next one.
	return func() {
		// End the hold, so a later Close releases the stage itself.
		s.mtx.Lock()
		s.admitted = false
		closed := s.closed
		s.mtx.Unlock()

		// Release the stage of a database that closed meanwhile, then txMtx.
		if closed {
			s.releaseStage()
		}
		release()
	}, nil
}

// NewWorldBackedSql opens a world-backed SQL database at the object's current
// root. The database stages its writes until it publishes the root that
// references them. Close releases the stage. opts configure the database.
func NewWorldBackedSql(
	ctx context.Context,
	ws world.WorldState,
	objectKey string,
	opts ...sql_mysql.Option,
) (*WorldBackedSql, error) {
	// Validate the World, storage cursor and SQL object key before opening the store.
	if ws == nil {
		return nil, objecttype.ErrWorldStateRequired
	}
	if objectKey == "" {
		return nil, world.ErrEmptyObjectKey
	}

	// Open a staged cursor at the object's current root.
	root, stage, rootRef, err := world.OpenStagedObject(ctx, ws, objectKey)
	if err != nil {
		return nil, err
	}

	// Open the database on the staged root.
	st := &WorldBackedSql{
		ws:        ws,
		key:       objectKey,
		stage:     stage,
		worldRoot: rootRef,
	}
	st.inner = sql_mysql.NewMysql(root, st.captureCommittedRoot, opts...)
	return st, nil
}

// restage moves the database to a new stage at the object's current root when the
// World retired its stage, such as after a removal replaced the World's block
// key. The caller holds txMtx.
func (s *WorldBackedSql) restage(ctx context.Context) error {
	// Keep a stage that takes writes.
	retired, err := world.StageRetired(ctx, s.stage)
	if err != nil || !retired {
		return err
	}

	return s.replaceStage(ctx)
}

// replaceStage installs the cursor and World root from one fresh read.
// The caller holds txMtx until both have moved.
func (s *WorldBackedSql) replaceStage(ctx context.Context) error {
	// Open the replacement before releasing the old stage.
	root, stage, rootRef, err := world.OpenStagedObject(ctx, s.ws, s.key)
	if err != nil {
		return err
	}
	if err := s.inner.SetRootCursor(ctx, root); err != nil {
		stage.Release()
		return err
	}
	s.stage.Release()
	s.stage, s.worldRoot = stage, rootRef
	return nil
}

// baseRoot returns ref, the root the database is at, as the World names it when
// the World gave it. Following a root can change its transform table, and an
// operation whose base differs from the World's replays its changes instead of
// taking the root. The caller holds txMtx.
func (s *WorldBackedSql) baseRoot(ref *bucket.ObjectRef) *bucket.ObjectRef {
	if ref.GetRootRef().EqualsRef(s.worldRoot.GetRootRef()) {
		return s.worldRoot.Clone()
	}
	return ref
}

// Close releases the database's cursor and stage. A write transaction still
// open, such as one waiting for its World operation when its client
// disconnected, keeps both until it ends.
func (s *WorldBackedSql) Close() {
	// Close the database once, leaving the release to an admitted holder.
	if s == nil {
		return
	}
	s.mtx.Lock()
	idle := !s.closed && !s.admitted
	s.closed = true
	s.mtx.Unlock()

	// Release an idle database now.
	if idle {
		s.releaseStage()
	}
}

// releaseStage closes the inner database and releases its stage. It runs once,
// from Close or from the holder of txMtx that Close left it to.
func (s *WorldBackedSql) releaseStage() {
	_ = s.inner.Close()
	s.stage.Release()
}

// NewSqlTransaction opens a SQL transaction.
func (s *WorldBackedSql) NewSqlTransaction(
	ctx context.Context,
	write bool,
	dsn string,
) (hydra_sql.SqlTransaction, error) {
	// Admit readers only before or after a writer's World publication, never between
	// its inner commit and publication. Existing readers retain the inner read gate.
	release, err := s.admit(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	if s.failure != nil {
		release()
		return nil, s.failure
	}

	// Capture the root only after admission confirms the store is usable.
	var baseRoot *bucket.ObjectRef
	if write {
		// Leave a stage the World retired first.
		if err := s.restage(ctx); err != nil {
			release()
			return nil, err
		}
		baseRoot, err = s.inner.GetRootNodeRef(ctx)
		if err != nil {
			release()
			return nil, err
		}
		baseRoot = s.baseRoot(baseRoot)
	}

	// Open the SQL transaction and release the writer lock if opening fails.
	tx, err := s.inner.NewSqlTransaction(ctx, write, dsn)
	if err != nil {
		release()
		return nil, err
	}
	if !write {
		release()
		return tx, nil
	}

	// Track the writable SQL transaction until it releases its writer lock.
	wtx := &worldBackedSqlTx{
		store:        s,
		inner:        tx,
		dsn:          dsn,
		baseRoot:     baseRoot,
		writeRelease: release,
	}
	s.mtx.Lock()
	s.tx = wtx
	s.mtx.Unlock()
	return wtx, nil
}

func (s *WorldBackedSql) captureCommittedRoot(root *bucket.ObjectRef) error {
	// Capture the committed SQL root on the active transaction.
	if root == nil || root.GetEmpty() {
		return errors.New("sql/db: committed root is empty")
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.tx == nil {
		return errors.New("sql/db: committed root captured without active transaction")
	}
	s.tx.committedRoot = root.Clone()
	return nil
}

func (s *WorldBackedSql) clearActiveTx(tx *worldBackedSqlTx) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.tx == tx {
		s.tx = nil
	}
}

func (s *WorldBackedSql) refreshInnerRoot(ctx context.Context) error {
	// Reload the SQL root from the World object.
	obj, err := world.MustGetObject(ctx, s.ws, s.key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	root, _, err := obj.GetRootRef(ctx)
	if err != nil {
		return err
	}

	// The database's cursor reads under the transform it opened with, so a
	// root the World wrote under another needs a new cursor.
	held, err := s.inner.GetRootNodeRef(ctx)
	if err != nil {
		return err
	}
	if !held.GetTransformConf().EqualVT(root.GetTransformConf()) ||
		!held.GetTransformConfRef().EqualsRef(root.GetTransformConfRef()) ||
		!held.SameTransformTable(root.GetTransformConfId(), root.GetEarlierTransformConfs()) {
		return s.replaceStage(ctx)
	}

	// Only the block reference changed. Keep the cursor's transform table.
	if err := s.inner.SetRootNodeRef(ctx, root); err != nil {
		return err
	}
	s.worldRoot = root
	return nil
}

type worldBackedSqlTx struct {
	store         *WorldBackedSql
	inner         hydra_sql.SqlTransaction
	dsn           string
	baseRoot      *bucket.ObjectRef
	committedRoot *bucket.ObjectRef
	statements    []*SqlStatement
	releaseOnce   sync.Once
	// writeRelease returns writer admission after inner storage users finish.
	writeRelease func()
}

// Commit commits the SQL transaction and advances the world object root.
func (t *worldBackedSqlTx) Commit(ctx context.Context) error {
	// Commit the SQL transaction and release its writer lock afterward.
	defer t.releaseWrite()
	t.committedRoot = nil
	if err := t.inner.Commit(ctx); err != nil {
		return err
	}
	root := t.committedRoot
	if root == nil {
		return t.publicationFailed(errors.New("sql/db: committed root was not captured"))
	}

	// Advance the World object root with the committed SQL statements,
	// rehearsed outside the writer slot first, then drop the stage's ownership
	// of the root: the World now references it, or the operation failed and
	// nothing will reference the root. A lost release only keeps the root until
	// Close.
	_, _, err := world.ApplyRehearsed(ctx, t.store.ws, NewSqlSetRootOp(t.store.key, t.baseRoot, root, t.statements), peer.ID(""))
	_ = t.store.stage.ReleaseRoots(ctx, []*block.BlockRef{root.GetRootRef()})
	if err != nil {
		return t.publicationFailed(err)
	}
	if err := t.store.refreshInnerRoot(ctx); err != nil {
		return t.publicationFailed(err)
	}
	return nil
}

// publicationFailed closes admission before releasing the writer's publication
// gate. Another client must never observe the unpublished private SQL root.
func (t *worldBackedSqlTx) publicationFailed(err error) error {
	failure := &CommitPersistedError{Err: err}
	t.store.failure = failure
	return failure
}

// Discard discards the SQL transaction.
func (t *worldBackedSqlTx) Discard() {
	t.inner.Discard()
	t.releaseWrite()
}

func (t *worldBackedSqlTx) releaseWrite() {
	t.releaseOnce.Do(func() {
		t.store.clearActiveTx(t)
		t.writeRelease()
	})
}

// GetReadOnly returns if the transaction is read-only.
func (t *worldBackedSqlTx) GetReadOnly() bool {
	return t.inner.GetReadOnly()
}

// GetSqlOps returns the SQL operations interface.
func (t *worldBackedSqlTx) GetSqlOps(ctx context.Context) (hydra_sql.SqlOps, error) {
	ops, err := t.inner.GetSqlOps(ctx)
	if err != nil || t.inner.GetReadOnly() {
		return ops, err
	}
	return &recordingSqlOps{tx: t, inner: ops}, nil
}

// LoadTable fills an empty table with rows in ascending primary key order. The
// World operation does not carry the rows, so Commit fails with ErrLoadConflict
// when another client of the World object committed since the transaction began.
func (t *worldBackedSqlTx) LoadTable(ctx context.Context, database, table string, rows iter.Seq2[sql.Row, error]) error {
	// Load through the database's own transaction.
	loader, ok := t.inner.(sql_mysql.TableLoader)
	if !ok {
		return errors.New("sql/db: the database does not load tables in bulk")
	}
	if err := loader.LoadTable(ctx, database, table, rows); err != nil {
		return err
	}

	// Record the load so the operation is never rebased without it.
	statement, err := buildSqlStatement(SqlStatementKind_SQL_STATEMENT_KIND_LOAD, t.dsn, database+"."+table, nil)
	if err != nil {
		return err
	}
	t.statements = append(t.statements, statement)
	return nil
}

type recordingSqlOps struct {
	tx    *worldBackedSqlTx
	inner hydra_sql.SqlOps
}

// Exec records a mutation using the context-free SQL operations contract.
func (o *recordingSqlOps) Exec(query string, args []driver.Value) (driver.Result, error) {
	return o.ExecContext(context.Background(), query, sql_driver.ConvertToNamedValues(args))
}

// ExecContext records a successful mutation for deterministic World replay.
func (o *recordingSqlOps) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	// Execute the SQL statement and record it for World root replay.
	statement, err := buildSqlStatement(SqlStatementKind_SQL_STATEMENT_KIND_EXEC, o.tx.dsn, query, args)
	if err != nil {
		return nil, err
	}
	res, err := o.inner.ExecContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	o.tx.statements = append(o.tx.statements, statement)
	return res, nil
}

// Query records a query using the context-free SQL operations contract.
func (o *recordingSqlOps) Query(query string, args []driver.Value) (driver.Rows, error) {
	return o.QueryContext(context.Background(), query, sql_driver.ConvertToNamedValues(args))
}

// QueryContext records a successful query for deterministic World replay.
func (o *recordingSqlOps) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	// Query the SQL transaction and record the statement for World root replay.
	statement, err := buildSqlStatement(SqlStatementKind_SQL_STATEMENT_KIND_QUERY, o.tx.dsn, query, args)
	if err != nil {
		return nil, err
	}
	rows, err := o.inner.QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	o.tx.statements = append(o.tx.statements, statement)
	return rows, nil
}

var (
	_ hydra_sql.SqlStore       = (*WorldBackedSql)(nil)
	_ hydra_sql.SqlTransaction = (*worldBackedSqlTx)(nil)
	_ hydra_sql.SqlOps         = (*recordingSqlOps)(nil)
	_ sql_mysql.TableLoader    = (*worldBackedSqlTx)(nil)
)
