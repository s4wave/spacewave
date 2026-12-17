//go:build !js

package plugin_host_process

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-billy/v6/memfs"
	billy_util "github.com/go-git/go-billy/v6/util"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
)

// TestProcessHostStartInfoHostSurface launches a plugin entrypoint that records
// the start info the host passed in its environment, and checks the surface
// the host sends: unspecified from a host nobody configured, which the plugin
// resolves to the web surface, and the configured surface otherwise, with the
// instance key unchanged.
func TestProcessHostStartInfoHostSurface(t *testing.T) {
	cases := []struct {
		name      string
		configure func(*ProcessHost)
		sent      bldr_plugin.PluginHostSurface
		effective bldr_plugin.PluginHostSurface
	}{
		{"unconfigured", func(*ProcessHost) {}, bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_UNSPECIFIED, bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_WEB},
		{"web", func(h *ProcessHost) { h.SetHostSurface(bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_WEB) }, bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_WEB, bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_WEB},
		{"terminal", func(h *ProcessHost) { h.SetHostSurface(bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_TERMINAL) }, bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_TERMINAL, bldr_plugin.PluginHostSurface_PLUGIN_HOST_SURFACE_TERMINAL},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Build an executable entrypoint that writes its start info to a file.
			host := newTestProcessHost(t)
			c.configure(host)
			out := filepath.Join(t.TempDir(), "start-info")
			t.Setenv("TEST_START_INFO_OUT", out)
			script := []byte("#!/bin/sh\nprintf %s \"$BLDR_PLUGIN_START_INFO\" > \"$TEST_START_INFO_OUT\"\n")
			memFS := memfs.New()
			handle, err := unixfs.NewFSHandle(unixfs_billy.NewBillyFSCursor(memFS, ""))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(handle.Release)
			bfs := unixfs_billy.NewBillyFS(t.Context(), handle, "", time.Now())
			if err := billy_util.WriteFile(bfs, "entrypoint", script, 0o755); err != nil {
				t.Fatal(err)
			}

			// Run the entrypoint through the host. It exits without serving the
			// plugin protocol, so the launch itself reports an error.
			_ = host.ExecutePlugin(t.Context(), "colors", "space-a", "exec1", "root", "entrypoint", handle, handle, srpc.NewMux(), nil)

			// Read the start info the entrypoint saw.
			encoded, err := os.ReadFile(out)
			if err != nil {
				t.Fatalf("the entrypoint did not run: %v", err)
			}
			info, err := bldr_plugin.UnmarshalPluginStartInfoJsonBase64(string(encoded))
			if err != nil {
				t.Fatal(err)
			}
			if info.GetHostSurface() != c.sent || info.EffectiveHostSurface() != c.effective {
				t.Fatalf("start info surface = %v (effective %v); want %v (effective %v)", info.GetHostSurface(), info.EffectiveHostSurface(), c.sent, c.effective)
			}
			if info.GetInstanceKey() != "space-a" || info.GetPluginId() != "colors" {
				t.Fatalf("start info identity = %q/%q; the surface changed the instance key", info.GetPluginId(), info.GetInstanceKey())
			}
		})
	}
}
