//go:build !goscript

package plugin_host_wazero_quickjs

import (
	"testing"

	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
)

// TestQuickJsHostHostSurface checks that a QuickJS host nobody configured
// starts the web surface, and that the surface set on it reaches each start
// info it builds.
func TestQuickJsHostHostSurface(t *testing.T) {
	// A host nobody configured sends no surface, which means web.
	h := &WazeroQuickJsHost{}
	info := h.surface.NewStartInfo("inst1", "colors", "space-a", "root")
	if info.GetHostSurface() != bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_UNSPECIFIED || info.EffectiveHostSurface() != bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_WEB {
		t.Fatalf("unconfigured surface = %v", info.GetHostSurface())
	}

	// A configured host sends its surface and leaves the instance key alone.
	h.SetHostSurface(bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_TERMINAL)
	info = h.surface.NewStartInfo("inst2", "colors", "space-a", "root")
	if info.GetHostSurface() != bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_TERMINAL || info.GetInstanceKey() != "space-a" {
		t.Fatalf("configured start info = %v", info)
	}
}
