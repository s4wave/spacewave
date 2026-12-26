package bldr_plugin

import "testing"

func BenchmarkPluginDistHTTPPath(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		p := PluginDistHTTPPath("aperture-demo", "dist/app/index.js")
		if len(p) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkPluginAssetHTTPPath(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		p := PluginAssetHTTPPath("aperture-demo", "v/b/fe/assets/main.js")
		if len(p) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkPinAssetsHrefHit(b *testing.B) {
	info := NewPluginContextInfo(
		&PluginMeta{PluginId: "aperture-demo"},
		"default",
		"QmManifestRootHash1234567890abcdef",
	)
	href := PluginAssetHTTPPath("aperture-demo", "v/b/fe/assets/main.js")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out := info.PinAssetsHref(href)
		if out == href {
			b.Fatal("expected pinned href")
		}
	}
}

func BenchmarkPinAssetsHrefMiss(b *testing.B) {
	info := NewPluginContextInfo(
		&PluginMeta{PluginId: "aperture-demo"},
		"default",
		"QmManifestRootHash1234567890abcdef",
	)
	href := "/other/assets/main.js"
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out := info.PinAssetsHref(href)
		if out != href {
			b.Fatal("expected unchanged href")
		}
	}
}
