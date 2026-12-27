package mysql

import (
	"context"

	sqle "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
)

// RootCursor is the minimal cursor surface Mysql needs to read and update the
// root object reference.
type RootCursor interface {
	// BuildTransaction opens a block transaction at the committed root.
	BuildTransaction(*block.PutOpts) (*block.Transaction, *block.Cursor)
	// GetRef returns the committed root object reference.
	GetRef() *bucket.ObjectRef
	// SetRootRef advances the committed root to ref.
	SetRootRef(*block.BlockRef)
}

// Mysql is the root of a mysql server data structure, containing named databases.
type Mysql struct {
	// engine keeps planning and variable state across transactions.
	engine *sqle.Engine
	// borrowed reports that the engine is the caller's, who closes it.
	borrowed bool
	// root is the committed root and the gate its transactions hold.
	root *storeRoot
}

// CommitFn is a function to call with the updated root before confirming it.
// Should be used to write the updated state back to storage.
// Note: engine rmtx is locked while cb is called, do not block or call engine funcs!
// If an error is returned the change will be rolled back.
// Do not change the nrootBcs during this call.
type CommitFn func(nref *bucket.ObjectRef) error

// Option configures a Mysql handle.
type Option func(*Mysql)

// WithTableFormat stores tables in format when the handle creates the store's
// first database. A store that has a database keeps the format it recorded.
func WithTableFormat(format TableFormat) Option {
	return func(t *Mysql) {
		t.root.tableFormat = format
	}
}

// WithSortDir sets the directory where building a large index writes its sort
// files, instead of the system's temporary directory. The files hold index keys
// in plain text, and a build removes them when it ends.
func WithSortDir(dir string) Option {
	return func(t *Mysql) {
		t.root.sortDir = dir
	}
}

// Engine plans and runs statements. Building one costs more than most short
// transactions, so a caller that opens many short-lived handles lends them one.
// Any number of handles use it at once, each statement on the storage of its own
// transaction. They share its variables that no session sets, its named locks
// and its process list.
type Engine struct {
	// engine is the planner, whose catalog finds a statement's storage in its
	// context.
	engine *sqle.Engine
}

// NewEngine returns an engine to lend to handles with WithEngine.
func NewEngine() *Engine {
	return &Engine{engine: sqle.NewDefault(&databaseProvider{})}
}

// Close releases the engine after every handle that borrowed it is done.
func (e *Engine) Close() error { return e.engine.Close() }

// WithEngine runs the handle's statements on engine, which the caller closes,
// instead of one the handle builds.
func WithEngine(engine *Engine) Option {
	return func(t *Mysql) {
		t.engine, t.borrowed = engine.engine, true
	}
}

// NewMysql creates a handle with an optional root object cursor pointing to the
// tree. The cursor ref can be empty to indicate a new tree.
func NewMysql(rootCursor RootCursor, commitFn CommitFn, opts ...Option) *Mysql {
	t := &Mysql{root: &storeRoot{cursor: rootCursor, commitFn: commitFn}}
	for _, opt := range opts {
		opt(t)
	}
	if t.engine == nil {
		t.engine = NewEngine().engine
	}
	return t
}

// Variables returns the engine variable bundle shared by the engine's sessions.
func (t *Mysql) Variables() *sql.EngineVariables { return t.engine.Variables() }

// Close releases the handle's own engine after every store transaction has
// finished. A borrowed engine stays open.
func (t *Mysql) Close() error {
	if t.borrowed {
		return nil
	}
	return t.engine.Close()
}

// GetRootNodeRef returns the reference to the root node.
func (t *Mysql) GetRootNodeRef(ctx context.Context) (*bucket.ObjectRef, error) {
	return t.root.getRef(ctx)
}

// SetRootNodeRef switches the root cursor to an externally advanced root.
func (t *Mysql) SetRootNodeRef(ctx context.Context, ref *bucket.ObjectRef) error {
	return t.root.setRef(ctx, ref)
}

// SetRootCursor replaces the root cursor, such as when the stage behind it
// takes no more writes, and keeps the engine and its variables. It waits for the
// open transactions, which read through the cursor it replaces. The caller then
// releases that cursor.
func (t *Mysql) SetRootCursor(ctx context.Context, cursor RootCursor) error {
	return t.root.setCursor(ctx, cursor)
}

// NewMysqlTransaction returns a transaction against the db.
func (t *Mysql) NewMysqlTransaction(ctx context.Context, write bool) (*Tx, error) {
	// Hold the database root lock for the requested transaction mode.
	release, err := t.root.lock(ctx, write)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}

	// Load the root and construct the transaction with its database catalog.
	rn, btx, bcs, err := t.root.fetch(ctx, write)
	atx := &Tx{
		store:   t.root,
		engine:  t.engine,
		write:   write,
		root:    rn,
		tx:      btx,
		bcs:     bcs,
		openDbs: make(map[string]*Database),
		unlock:  release,
	}
	if err != nil {
		atx.Discard()
		return nil, err
	}
	return atx, nil
}
