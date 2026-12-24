package os_build_service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_build "github.com/s4wave/spacewave/os/build"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// replayingWorldState runs every storage callback twice, as a World does when
// its engine is replaced just as the callback finishes.
type replayingWorldState struct {
	world.WorldState
}

// AccessWorldState runs cb to completion, then replays it.
func (s replayingWorldState) AccessWorldState(ctx context.Context, ref *bucket.ObjectRef, cb func(*bucket_lookup.Cursor) error) error {
	if err := s.WorldState.AccessWorldState(ctx, ref, cb); err != nil {
		return err
	}
	return s.WorldState.AccessWorldState(ctx, ref, cb)
}

// TestTreeInspectionSurvivesReplay tests that a replayed storage read counts
// each entry of an output tree once.
func TestTreeInspectionSurvivesReplay(t *testing.T) {
	// Store a tree with a nested file.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"etc/hostname": "node\n", "init": "#!/bin/sh\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os_build.StoreDirAsUnixFS(ctx, tb.Engine, "os/test/replay", dir, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}

	// Compare each inspector's manifest with and without the replay.
	replaying := replayingWorldState{tb.WorldState}
	for name, inspect := range map[string]func(ws world.WorldState) (*os_build.TreeManifest, error){
		"handoff role": func(ws world.WorldState) (*os_build.TreeManifest, error) {
			return os_build.InspectHandoffTree(ctx, ws, "role:base_root", root)
		},
		"output": func(ws world.WorldState) (*os_build.TreeManifest, error) {
			return os_build.InspectUnixFSTree(ctx, ws, "output", root)
		},
		"board": func(ws world.WorldState) (*os_build.TreeManifest, error) {
			tree, err := inspectBoardOutputTree(ctx, ws, &os_build.Plan{}, &os_build.RunSnapshot{}, os_sources.ProviderKind(""), "images", root)
			if err != nil {
				return nil, err
			}
			return tree.Manifest, nil
		},
	} {
		want, err := inspect(tb.WorldState)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := inspect(replaying)
		if err != nil {
			t.Fatalf("%s: replayed: %v", name, err)
		}
		if want.EntryCount != 2 || got.EntryCount != want.EntryCount || got.TotalBytes != want.TotalBytes || got.Digest != want.Digest {
			t.Fatalf("%s: replayed manifest has %d entries, %d bytes, digest %s; want %d, %d, %s",
				name, got.EntryCount, got.TotalBytes, got.Digest, want.EntryCount, want.TotalBytes, want.Digest)
		}
	}
}
