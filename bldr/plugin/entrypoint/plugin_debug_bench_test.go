//go:build !js

package plugin_entrypoint

import (
	"testing"

	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
)

func BenchmarkPluginIdentityText(b *testing.B) {
	info := &bldr_plugin.PluginStartInfo{
		PluginId:     "aperture/example-plugin",
		InstanceKey:  "space-alpha",
		InstanceId:   "inst-0123456789abcdef",
		ManifestRoot: "QmManifestRootHash1234567890abcdef",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out := pluginIdentityText(info)
		if len(out) == 0 {
			b.Fatal("empty")
		}
	}
}
