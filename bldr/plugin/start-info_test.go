package bldr_plugin

import (
	"testing"
)

// TestPluginStartInfoHostSurface checks that an omitted surface resolves to the
// web surface, that each selected surface survives the JSON and binary
// encodings a host and plugin exchange, and that the surface never changes the
// instance key.
func TestPluginStartInfoHostSurface(t *testing.T) {
	cases := []struct {
		name      string
		surface   PluginHostSurface
		effective PluginHostSurface
	}{
		{"omitted", PluginHostSurface_PLUGIN_HOST_SURFACE_UNSPECIFIED, PluginHostSurface_PLUGIN_HOST_SURFACE_WEB},
		{"web", PluginHostSurface_PLUGIN_HOST_SURFACE_WEB, PluginHostSurface_PLUGIN_HOST_SURFACE_WEB},
		{"terminal", PluginHostSurface_PLUGIN_HOST_SURFACE_TERMINAL, PluginHostSurface_PLUGIN_HOST_SURFACE_TERMINAL},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Build the start info through the constructor the hosts use.
			info := NewPluginStartInfoWithSurface("inst1", "colors", "space-a", "root", c.surface)
			if got := info.EffectiveHostSurface(); got != c.effective {
				t.Fatalf("effective surface = %v; want %v", got, c.effective)
			}

			// Round trip the JSON environment encoding.
			encoded, err := info.MarshalJsonBase64()
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := UnmarshalPluginStartInfoJsonBase64(encoded)
			if err != nil {
				t.Fatal(err)
			}
			if decoded.GetHostSurface() != c.surface || decoded.EffectiveHostSurface() != c.effective {
				t.Fatalf("JSON round trip surface = %v; want %v", decoded.GetHostSurface(), c.surface)
			}

			// Round trip the binary encoding.
			data, err := info.MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			binary := &PluginStartInfo{}
			if err := binary.UnmarshalVT(data); err != nil {
				t.Fatal(err)
			}
			if !binary.EqualVT(info) || binary.GetHostSurface() != c.surface {
				t.Fatalf("binary round trip = %v; want %v", binary, info)
			}

			// The identity is untouched by the surface.
			if decoded.GetInstanceKey() != "space-a" || decoded.GetPluginId() != "colors" {
				t.Fatalf("identity = %q/%q", decoded.GetPluginId(), decoded.GetInstanceKey())
			}
		})
	}
}

// TestPluginStartInfoOmittedSurfaceDecodes checks start info JSON from a host
// that predates the field, which has no host surface at all.
func TestPluginStartInfoOmittedSurfaceDecodes(t *testing.T) {
	// Encode a start info made by the constructor with no surface argument.
	old := NewPluginStartInfo("inst1", "colors", "space-a", "root")
	encoded, err := old.MarshalJsonBase64()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := UnmarshalPluginStartInfoJsonBase64(encoded)
	if err != nil {
		t.Fatal(err)
	}

	// An omitted surface is unspecified on the wire and the web surface in effect.
	if decoded.GetHostSurface() != PluginHostSurface_PLUGIN_HOST_SURFACE_UNSPECIFIED {
		t.Fatalf("surface = %v; want unspecified", decoded.GetHostSurface())
	}
	if decoded.EffectiveHostSurface() != PluginHostSurface_PLUGIN_HOST_SURFACE_WEB {
		t.Fatalf("effective surface = %v; want web", decoded.EffectiveHostSurface())
	}
	if (*PluginStartInfo)(nil).EffectiveHostSurface() != PluginHostSurface_PLUGIN_HOST_SURFACE_WEB {
		t.Fatal("a nil start info does not select the web surface")
	}
}

// TestHostSurfaceSelector checks that a selector nobody set starts the web
// surface and that a set selector stamps each start info it builds.
func TestHostSurfaceSelector(t *testing.T) {
	// A zero selector sends no surface, which means web.
	var s HostSurfaceSelector
	info := s.NewStartInfo("inst1", "colors", "", "root")
	if info.GetHostSurface() != PluginHostSurface_PLUGIN_HOST_SURFACE_UNSPECIFIED || info.EffectiveHostSurface() != PluginHostSurface_PLUGIN_HOST_SURFACE_WEB {
		t.Fatalf("zero selector surface = %v", info.GetHostSurface())
	}

	// A set selector sends its surface, and changing it affects later starts only.
	s.Set(PluginHostSurface_PLUGIN_HOST_SURFACE_TERMINAL)
	terminal := s.NewStartInfo("inst2", "colors", "", "root")
	if terminal.GetHostSurface() != PluginHostSurface_PLUGIN_HOST_SURFACE_TERMINAL || info.GetHostSurface() != PluginHostSurface_PLUGIN_HOST_SURFACE_UNSPECIFIED {
		t.Fatal("the selector did not stamp only later start infos")
	}
}
