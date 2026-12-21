package space_world_ops

import (
	"maps"
	"slices"
	"testing"

	space_world "github.com/s4wave/spacewave/core/space/world"
)

// TestPinnedPluginBuildsCollectsEveryPin checks that PinnedPluginBuilds returns
// every installation key of every plugin and the key of each catalog reference
// that pins one, and leaves out a reference that follows the catalog's newest
// build.
func TestPinnedPluginBuildsCollectsEveryPin(t *testing.T) {
	// Pin builds of two plugins, one through a catalog reference.
	settings := &space_world.SpaceSettings{PluginInstallations: map[string]*space_world.SpacePluginInstallation{
		"gizmo": {ManifestKeys: []string{"g2", "g1"}},
		"other": {
			ManifestKeys: []string{"o1"},
			CatalogRefs: []*space_world.CatalogManifestRef{
				{CatalogSpaceId: "catalog", ManifestKey: "c1"},
				{CatalogSpaceId: "catalog", FollowLatest: true},
			},
		},
	}}

	// Every pinned key appears once, and missing settings pin nothing.
	got := slices.Sorted(maps.Keys(PinnedPluginBuilds(settings)))
	if want := []string{"c1", "g1", "g2", "o1"}; !slices.Equal(got, want) {
		t.Fatalf("pinned = %v, want %v", got, want)
	}
	if pinned := PinnedPluginBuilds(nil); len(pinned) != 0 {
		t.Fatalf("nil settings pinned %v", pinned)
	}
}
