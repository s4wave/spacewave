package bldr_manifest_world

import (
	"strconv"
	"testing"

	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
)

func makeBenchManifests(n int) []*CollectedManifest {
	platforms := []string{"linux/amd64", "darwin/arm64", "web/js/wasm", "js"}
	buildTypes := []string{string(bldr_manifest.BuildType_DEV), string(bldr_manifest.BuildType_RELEASE)}
	out := make([]*CollectedManifest, n)
	for i := range n {
		out[i] = &CollectedManifest{
			Manifest: &bldr_manifest.Manifest{
				Meta: &bldr_manifest.ManifestMeta{
					ManifestId: "plugin-a",
					PlatformId: platforms[i%len(platforms)],
					BuildType:  buildTypes[i%len(buildTypes)],
					Rev:        uint64(n - i),
				},
			},
			ManifestKey: "manifest/" + strconv.Itoa(i),
		}
	}
	return out
}

// TestFilterCollectedManifestsPreservesOrder verifies the linear filter paths
// preserve sort order and drop non-matching entries accurately.
func TestFilterCollectedManifestsPreservesOrder(t *testing.T) {
	// Filter by platform id in both slice and map helpers.
	base := makeBenchManifests(16)
	byPlat := FilterCollectedManifestsByPlatformID(append([]*CollectedManifest(nil), base...), []string{"js"})
	if len(byPlat) != 4 {
		t.Fatalf("expected 4 js manifests, got %d", len(byPlat))
	}
	for i := 1; i < len(byPlat); i++ {
		if byPlat[i-1].GetRev() <= byPlat[i].GetRev() {
			t.Fatalf("platform filter did not preserve descending rev order at %d", i)
		}
	}
	m := map[string][]*CollectedManifest{"plugin-a": append([]*CollectedManifest(nil), base...)}
	FilterCollectedManifestsMapByPlatformID(m, []string{"darwin/arm64"})
	if len(m["plugin-a"]) != 4 {
		t.Fatalf("expected 4 darwin/arm64 manifests in map, got %d", len(m["plugin-a"]))
	}

	// Filter to the first entry per platform id.
	first := FilterCollectedManifestsByFirst(append([]*CollectedManifest(nil), base...))
	if len(first) != 4 {
		t.Fatalf("expected 4 unique platforms, got %d", len(first))
	}
	if first[0].GetRev() != 16 || first[3].GetRev() != 13 {
		t.Fatalf("unexpected first revisions: got %d..%d", first[0].GetRev(), first[3].GetRev())
	}

	// Filter by build type and minimum revision.
	byType := FilterCollectedManifestsByBuildType(append([]*CollectedManifest(nil), base...), bldr_manifest.BuildType_RELEASE)
	if len(byType) != 8 {
		t.Fatalf("expected 8 release manifests, got %d", len(byType))
	}
	byRev := FilterCollectedManifestsByMinRev(append([]*CollectedManifest(nil), base...), 13)
	if len(byRev) != 4 {
		t.Fatalf("expected 4 manifests with rev >= 13, got %d", len(byRev))
	}
}

// BenchmarkFilterCollectedManifestsByPlatformID measures n vs 10n scaling for
// platform filtering.
func BenchmarkFilterCollectedManifestsByPlatformID(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			template := makeBenchManifests(n)
			work := make([]*CollectedManifest, n)
			b.ResetTimer()
			for b.Loop() {
				copy(work, template)
				out := FilterCollectedManifestsByPlatformID(work, []string{"js"})
				if len(out) == 0 {
					b.Fatal("empty result")
				}
			}
		})
	}
}

// BenchmarkFilterCollectedManifestsByFirst measures n vs 10n scaling for
// first-per-platform deduplication.
func BenchmarkFilterCollectedManifestsByFirst(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			template := makeBenchManifests(n)
			work := make([]*CollectedManifest, n)
			b.ResetTimer()
			for b.Loop() {
				copy(work, template)
				out := FilterCollectedManifestsByFirst(work)
				if len(out) != 4 {
					b.Fatalf("expected 4, got %d", len(out))
				}
			}
		})
	}
}

// BenchmarkFilterCollectedManifestsByMinRev measures n vs 10n scaling for
// minimum-revision filtering.
func BenchmarkFilterCollectedManifestsByMinRev(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			template := makeBenchManifests(n)
			work := make([]*CollectedManifest, n)
			minRev := uint64(n - n/10)
			b.ResetTimer()
			for b.Loop() {
				copy(work, template)
				out := FilterCollectedManifestsByMinRev(work, minRev)
				if len(out) == 0 {
					b.Fatal("empty result")
				}
			}
		})
	}
}
