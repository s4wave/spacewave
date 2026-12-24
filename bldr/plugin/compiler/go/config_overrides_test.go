package bldr_plugin_compiler_go

import (
	"slices"
	"testing"

	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
)

// TestFlattenPlatformTypesPrefersFullPlatformID requires the override for the
// exact platform to win over the one for its platform family.
func TestFlattenPlatformTypesPrefersFullPlatformID(t *testing.T) {
	// Set the same field for the family, for the exact platform and for another one.
	conf := &Config{
		ProjectId:   "default",
		LinkerFlags: []string{"default"},
		PlatformTypes: map[string]*Config{
			"desktop":              {ProjectId: "family", WebPluginId: "family", LinkerFlags: []string{"family"}},
			"desktop/darwin/arm64": {ProjectId: "exact", LinkerFlags: []string{"exact"}},
			"desktop/linux/amd64":  {ProjectId: "other"},
		},
	}
	platform, err := bldr_platform.ParsePlatform("desktop/darwin/arm64")
	if err != nil {
		t.Fatal(err)
	}

	// The exact platform wins, and the family still sets what it alone names.
	conf.FlattenPlatformTypes(platform)
	if conf.GetProjectId() != "exact" || conf.GetWebPluginId() != "family" {
		t.Fatalf("project = %q, web plugin = %q, want exact and family", conf.GetProjectId(), conf.GetWebPluginId())
	}
	if want := []string{"default", "family", "exact"}; !slices.Equal(conf.GetLinkerFlags(), want) {
		t.Fatalf("linker flags = %v, want %v", conf.GetLinkerFlags(), want)
	}
	if conf.GetPlatformTypes() != nil {
		t.Fatalf("platform types = %v, want none after flattening", conf.GetPlatformTypes())
	}

	// A platform whose base and full IDs are equal applies its override once.
	conf = &Config{PlatformTypes: map[string]*Config{"js": {LinkerFlags: []string{"js"}}}}
	conf.FlattenPlatformTypes(bldr_platform.NewJsPlatform())
	if want := []string{"js"}; !slices.Equal(conf.GetLinkerFlags(), want) {
		t.Fatalf("linker flags = %v, want %v", conf.GetLinkerFlags(), want)
	}
}
