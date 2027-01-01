//go:build !js

package sdk_world_engine_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// TestWatchWorldObjectSeesReplacement deletes a watched object and creates it
// again in one commit, so it returns at the revision the watch already read.
// The watch must deliver the new value, then end once the object is deleted.
func TestWatchWorldObjectSeesReplacement(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		tb := world_testbed.MustDefault(t, t.Context())
		defer tb.Release()
		checkWatchReplacement(t, tb.Engine)
	})
	t.Run("sdk", func(t *testing.T) {
		engine, cleanup := setupSDKEngine(t.Context(), t)
		defer cleanup()
		checkWatchReplacement(t, engine)
	})
}

// checkWatchReplacement watches one object of engine while it replaces it.
func checkWatchReplacement(t *testing.T, engine world.Engine) {
	// Bound the watch, which waits forever when it misses a change.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const key = "watched"
	putWatched(ctx, t, engine, key, "first")

	// Write the next state while the watch handles the previous one, so the
	// watch must find it from what it read.
	steps := []func(){
		func() { putWatched(ctx, t, engine, key, "replaced") },
		func() { putWatched(ctx, t, engine, key, "again") },
		func() {
			if err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
				_, err := ws.DeleteObject(ctx, key)
				return err
			}); err != nil {
				t.Error(err)
			}
		},
	}
	var got []string
	err := s4wave_world.WatchWorldObject(ctx, world.NewEngineWorldState(engine, false), key,
		func(ctx context.Context, obj world.ObjectState) (*block_mock.Example, error) {
			return s4wave_world.ReadWorldBlock[block_mock.Example](ctx, obj)
		},
		func(state *block_mock.Example, _ bool) error {
			got = append(got, state.GetMsg())
			steps[len(got)-1]()
			return nil
		})

	// The watch ends with the deletion, after every value.
	if !errors.Is(err, world.ErrObjectNotFound) {
		t.Errorf("watch ended with %v, want %v", err, world.ErrObjectNotFound)
	}
	if want := []string{"first", "replaced", "again"}; !slices.Equal(got, want) {
		t.Errorf("watch read %q, want %q", got, want)
	}
}

// putWatched creates the object at key holding msg in one commit, deleting
// any object already there, so each one starts at the same revision.
func putWatched(ctx context.Context, t *testing.T, engine world.Engine, key, msg string) {
	t.Helper()
	if err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		if _, err := ws.DeleteObject(ctx, key); err != nil {
			return err
		}
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			bcs.SetBlock(block_mock.NewExample(msg), true)
			return nil
		})
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Error(err)
	}
}
