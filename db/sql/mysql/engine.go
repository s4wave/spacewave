package mysql

import sqle "github.com/dolthub/go-mysql-server"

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
