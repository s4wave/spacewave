package bldr_manifest

import "testing"

func BenchmarkNewManifestKey(b *testing.B) {
	meta := &ManifestMeta{
		ManifestId: "aperture/spacewave-desktop",
		BuildType:  string(BuildType_RELEASE),
		Rev:        42,
		PlatformId: "linux-amd64",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		k := NewManifestKey("spaces/alpha/app", meta)
		if len(k) == 0 {
			b.Fatal("empty key")
		}
	}
}
