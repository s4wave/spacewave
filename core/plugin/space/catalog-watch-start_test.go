//go:build !js

package plugin_space

import (
	"context"
	"sync"
	"testing"
	"time"

	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// publishOnReadEngine publishes a manifest right after the first read
// transaction opens, and holds back GetSeqno for a moment to let it happen first.
type publishOnReadEngine struct {
	world.Engine
	// publish commits the manifest.
	publish func() error
	// once guards publish.
	once sync.Once
	// published closes after publish returns.
	published chan struct{}
}

// GetSeqno waits briefly for the manifest, then returns the current revision.
func (e *publishOnReadEngine) GetSeqno(ctx context.Context) (uint64, error) {
	select {
	case <-e.published:
	case <-time.After(200 * time.Millisecond):
	}
	return e.Engine.GetSeqno(ctx)
}

// NewTransaction opens the transaction, then publishes the manifest once.
func (e *publishOnReadEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}
	e.once.Do(func() {
		err = e.publish()
		close(e.published)
	})
	if err != nil {
		tx.Discard()
		return nil, err
	}
	return tx, nil
}

// WatchIndexedChanges forwards the underlying indexed change feed.
func (e *publishOnReadEngine) WatchIndexedChanges(ctx context.Context, afterSeqno uint64, interest *world.ChangeInterest, cb func(uint64, *world.ChangeSet) error) error {
	return world.WatchInterestedChanges(ctx, e.Engine, afterSeqno, interest, cb)
}

// TestCatalogWatchSeesManifestPublishedDuringFirstRead checks that a manifest
// published after the first read of a followed catalog still wakes the loader.
func TestCatalogWatchSeesManifestPublishedDuringFirstRead(t *testing.T) {
	// Serve a catalog World that gains a manifest while it is first read.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	engine := &publishOnReadEngine{Engine: tb.Engine, published: make(chan struct{}), publish: func() error {
		return world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
			obj, err := ws.CreateObject(ctx, "manifests/new", &bucket.ObjectRef{})
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			return world_types.SetObjectType(ctx, ws, "manifests/new", bldr_manifest_world.ManifestTypeID)
		})
	}}

	// Follow the catalog, then read it as the loader does.
	woken := make(chan struct{}, 1)
	resolver := newCatalogManifestResolver(ctx, nil, logrus.NewEntry(logrus.New()), nil, func() {
		select {
		case woken <- struct{}{}:
		default:
		}
	})
	defer resolver.release()
	resolver.ensureFollowWatcher(ctx, "catalog", engine)
	if refs := resolver.readFollowLatest(ctx, engine, pluginReadinessPluginID); len(refs) != 0 {
		t.Fatalf("the first read returned %d manifests, want none", len(refs))
	}

	// The manifest missed the read, so the watch must report it.
	select {
	case <-woken:
	case <-time.After(5 * time.Second):
		t.Fatal("a manifest published during the first read never woke the loader")
	}
}
