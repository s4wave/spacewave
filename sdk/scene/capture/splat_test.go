package s4wave_scene_capture_test

import (
	"context"
	"testing"
	"testing/fstest"
	"time"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/forge/testbed"
	s4wave_scene_capture "github.com/s4wave/spacewave/sdk/scene/capture"
)

// TestStoreSourceIsDeterministic checks that two replicas that apply the same
// source at different times store the same root.
func TestStoreSourceIsDeterministic(t *testing.T) {
	// Store a Drive holding one video.
	ctx := t.Context()
	tb, err := testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	storeUnixFSTree(t, ctx, tb, "drive/a", fstest.MapFS{
		"room.mp4": &fstest.MapFile{Data: []byte("video"), Mode: 0o644, ModTime: time.Unix(1700000000, 0)},
	})

	// Store the source twice, some time apart.
	ws := world.NewEngineWorldState(tb.Engine, false)
	roots := make([]string, 0, 2)
	for _, key := range []string{"scene/a/source", "scene/b/source"} {
		if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, wtx world.WorldState) error {
			return s4wave_scene_capture.StoreSource(ctx, wtx, key, s4wave_scene_capture.VideoFile, "drive/a", "room.mp4")
		}); err != nil {
			t.Fatal(err)
		}
		obj, err := world.MustGetObject(ctx, ws, key)
		if err != nil {
			t.Fatal(err)
		}
		ref, _, err := obj.GetRootRef(ctx)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		roots = append(roots, ref.GetRootRef().MarshalString())
		time.Sleep(2 * time.Millisecond)
	}

	// Both replicas hold the same source.
	if roots[0] != roots[1] {
		t.Fatalf("source roots differ: %s and %s", roots[0], roots[1])
	}
}
