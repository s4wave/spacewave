package bldr_manifest_world

import (
	"context"
	"slices"
	"strings"
	"testing"

	manifest "github.com/s4wave/spacewave/bldr/manifest"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// retainTestManifest returns a collected build of id at rev for platform and
// build type, keyed by key.
func retainTestManifest(key, id, buildType, platform string, rev uint64) *CollectedManifest {
	meta := &manifest.ManifestMeta{ManifestId: id, BuildType: buildType, PlatformId: platform, Rev: rev}
	return &CollectedManifest{Manifest: &manifest.Manifest{Meta: meta}, ManifestKey: key}
}

// manifestKeys returns the object keys of manifests in order.
func manifestKeys(manifests []*CollectedManifest) []string {
	keys := make([]string, 0, len(manifests))
	for _, m := range manifests {
		keys = append(keys, m.ManifestKey)
	}
	return keys
}

// TestSupersededManifestsKeepsNewestDistinctRevisions checks that the newest
// retain revisions of each manifest ID, build type and platform stay, that
// builds sharing a revision count once and stay or go together, that keep
// protects an old build, and that a retain below one keeps everything.
func TestSupersededManifestsKeepsNewestDistinctRevisions(t *testing.T) {
	// Darwin production holds revs 1, 2, 3, 3 and 4; the two rev 3 builds
	// share a revision. Linux and development builds and a second plugin
	// each form their own group.
	manifests := []*CollectedManifest{
		retainTestManifest("d4", "gizmo", "production", "darwin", 4),
		retainTestManifest("d1", "gizmo", "production", "darwin", 1),
		retainTestManifest("d3a", "gizmo", "production", "darwin", 3),
		retainTestManifest("d2", "gizmo", "production", "darwin", 2),
		retainTestManifest("d3b", "gizmo", "production", "darwin", 3),
		retainTestManifest("l1", "gizmo", "production", "linux", 1),
		retainTestManifest("l9", "gizmo", "production", "linux", 9),
		retainTestManifest("dev1", "gizmo", "development", "darwin", 1),
		retainTestManifest("o1", "other", "production", "darwin", 1),
		retainTestManifest("o2", "other", "production", "darwin", 2),
		retainTestManifest("o3", "other", "production", "darwin", 3),
	}

	cases := []struct {
		name   string
		retain int
		keep   func(*CollectedManifest) bool
		want   []string
	}{
		{name: "retain zero keeps everything", retain: 0},
		{name: "retain negative keeps everything", retain: -1},
		{
			// Rev 3 counts once, so rev 2 is the second-newest revision.
			name:   "retain one keeps the newest revision of each group",
			retain: 1,
			want:   []string{"d1", "d3a", "d2", "d3b", "l1", "o1", "o2"},
		},
		{
			name:   "retain two keeps both builds of a shared revision",
			retain: 2,
			want:   []string{"d1", "d2", "o1"},
		},
		{
			name:   "retain three counts the shared revision once",
			retain: 3,
			want:   []string{"d1"},
		},
		{name: "retain above the revision count keeps everything", retain: 9},
		{
			name:   "keep protects a pinned old build",
			retain: 2,
			keep:   func(m *CollectedManifest) bool { return m.ManifestKey == "d1" },
			want:   []string{"d2", "o1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := manifestKeys(SupersededManifests(manifests, tc.retain, tc.keep))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("superseded = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestLinkedManifestsReadsLabeledBuilds checks that LinkedManifests returns the
// readable builds an object links under one manifest ID's label in key order,
// reports an unreadable build and a build of another ID linked under the label,
// and leaves out other labels and unlabeled bundle edges.
func TestLinkedManifestsReadsLabeledBuilds(t *testing.T) {
	// Start the manifest World with a plugin-host manifest store.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, ocs, releaseWorldStorage := newManifestTestWorld(t, ctx, le)
	defer releaseWorldStorage()
	ws, err := world_block.BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	const hostKey = "plugin-host"
	if _, err := CreateManifestStore(ctx, ws, hostKey); err != nil {
		t.Fatal(err.Error())
	}

	// Link two gizmo builds, one unreadable build and an other build under
	// the gizmo label, one other build under its own label, and a bundle
	// edge without a label.
	badRef := createTestManifestRef(t, ctx, tb, "gizmo", "js", 9).GetManifestRef().CloneVT()
	badRef.RootRef.Hash.Hash[0] ^= 0xff
	links := []struct {
		key, label string
		ref        *manifest.ManifestRef
	}{
		{key: "manifest/b", label: "gizmo", ref: createTestManifestRef(t, ctx, tb, "gizmo", "js", 2)},
		{key: "manifest/a", label: "gizmo", ref: createTestManifestRef(t, ctx, tb, "gizmo", "js", 1)},
		{key: "manifest/mislabeled", label: "gizmo", ref: createTestManifestRef(t, ctx, tb, "other", "js", 1)},
		{key: "manifest/other", label: "other", ref: createTestManifestRef(t, ctx, tb, "other", "js", 3)},
		{key: "manifest/bundle", label: "", ref: createTestManifestRef(t, ctx, tb, "gizmo", "js", 5)},
	}
	for _, link := range links {
		if _, _, err := SetManifest(ctx, ws, peer.ID("test"), link.key, link.ref.GetManifestRef()); err != nil {
			t.Fatal(err.Error())
		}
		if err := ws.SetGraphQuad(ctx, NewManifestQuad(hostKey, link.key, link.label)); err != nil {
			t.Fatal(err.Error())
		}
	}
	const badKey = "manifest/bad"
	if _, _, err := SetManifest(ctx, ws, peer.ID("test"), badKey, badRef); err != nil {
		t.Fatal(err.Error())
	}
	if err := ws.SetGraphQuad(ctx, NewManifestQuad(hostKey, badKey, "gizmo")); err != nil {
		t.Fatal(err.Error())
	}

	// The gizmo label yields both readable gizmo builds in key order.
	linked, unreadable, err := LinkedManifests(ctx, ws, hostKey, "gizmo")
	if err != nil {
		t.Fatal(err.Error())
	}
	if got, want := manifestKeys(linked), []string{"manifest/a", "manifest/b"}; !slices.Equal(got, want) {
		t.Fatalf("linked = %v, want %v", got, want)
	}
	if len(unreadable) != 2 {
		t.Fatalf("unreadable = %v, want the bad and mislabeled builds", unreadable)
	}
	if !strings.Contains(unreadable[0].Error(), badKey) || !strings.Contains(unreadable[1].Error(), "manifest/mislabeled") {
		t.Fatalf("unreadable = %v, want %s then manifest/mislabeled", unreadable, badKey)
	}

	// Every label appears once and the bundle edge adds none.
	ids, err := LinkedManifestIDs(ctx, ws, hostKey)
	if err != nil {
		t.Fatal(err.Error())
	}
	if want := []string{"gizmo", "other"}; !slices.Equal(ids, want) {
		t.Fatalf("linked ids = %v, want %v", ids, want)
	}

	// Both functions refuse an empty key.
	if _, _, err := LinkedManifests(ctx, ws, hostKey, ""); err == nil {
		t.Fatal("LinkedManifests accepted an empty manifest id")
	}
	if _, err := LinkedManifestIDs(ctx, ws, ""); err == nil {
		t.Fatal("LinkedManifestIDs accepted an empty object key")
	}
}
