//go:build !js

package world_block_test

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/s4db"
	"github.com/s4wave/spacewave/db/world"
)

// commitBetweenPagesEngine commits after every body page a transaction reads,
// and returns pages of one body.
type commitBetweenPagesEngine struct {
	world.Engine
	// commit writes to the World.
	commit func()
	// opened and discarded count read transactions.
	opened, discarded int
}

// NewTransaction opens a transaction whose page reads commit behind it.
func (e *commitBetweenPagesEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}
	e.opened++
	return &commitBetweenPagesTx{Tx: tx, engine: e}, nil
}

// commitBetweenPagesTx is a transaction of a commitBetweenPagesEngine.
type commitBetweenPagesTx struct {
	world.Tx
	engine *commitBetweenPagesEngine
}

// GetObjectBodiesBatchPage reads one body, then commits to the World.
func (t *commitBetweenPagesTx) GetObjectBodiesBatchPage(ctx context.Context, keys []string, _ int) ([]*world.ObjectBody, uint32, uint64, error) {
	bodies, consumed, seqno, err := t.Tx.GetObjectBodiesBatchPage(ctx, keys, 3000)
	t.engine.commit()
	return bodies, consumed, seqno, err
}

// Discard counts the release.
func (t *commitBetweenPagesTx) Discard() {
	t.engine.discarded++
	t.Tx.Discard()
}

// TestObjectBodiesBatchPinsView reads a batch of several pages through a live
// engine state while every page is followed by a commit that rewrites the objects
// the batch has not read yet. The batch must answer from the World it began on,
// through one transaction it releases.
func TestObjectBodiesBatchPinsView(t *testing.T) {
	// Store the objects.
	ctx := t.Context()
	fx := newEncryptedFileWorldFixture(t, filepath.Join(t.TempDir(), "pinned.s4wave"), s4db.Options{}, nil)
	defer fx.close()
	keys := []string{"obj/a", "obj/b", "obj/c", "obj/d"}
	want := make([][]byte, len(keys))
	for i, key := range keys {
		want[i] = bytes.Repeat([]byte{byte('A' + i)}, 2048)
		writeObjectBody(ctx, t, fx.engine, key, want[i])
	}

	// Read them while each page read rewrites every object.
	commits := 0
	engine := &commitBetweenPagesEngine{Engine: fx.engine, commit: func() {
		commits++
		for _, key := range keys {
			writeObjectBody(ctx, t, fx.engine, key, bytes.Repeat([]byte{byte(commits)}, 2048))
		}
	}}
	got, err := world.GetObjectBodiesBatch(ctx, world.NewEngineWorldState(engine, false), keys)
	if err != nil {
		t.Fatal(err)
	}
	requireBodies(t, "pinned read", got, keys, want...)
	if commits != len(keys) || engine.opened != 1 || engine.discarded != 1 {
		t.Fatalf("%d pages through %d transactions, %d released; want %d pages through one, released", commits, engine.opened, engine.discarded, len(keys))
	}
}
