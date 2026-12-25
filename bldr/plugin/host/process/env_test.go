package plugin_host_process

import (
	"slices"
	"testing"
)

func TestPluginProcessEnvOverridesHostLimits(t *testing.T) {
	// Verify daemon GOGC and GOMEMLIMIT are replaced by bounded plugin defaults.
	base := []string{
		"PATH=/usr/bin",
		"GOGC=100",
		"GOMEMLIMIT=4GiB",
		"GOMAXPROCS=4",
	}
	got := pluginProcessEnv(base, "BLDR_PLUGIN_ID=glados-core")
	if !slices.Contains(got, "GOGC=50") {
		t.Fatalf("expected default GOGC=50, got %v", got)
	}
	if !slices.Contains(got, "GOMEMLIMIT=1536MiB") {
		t.Fatalf("expected default GOMEMLIMIT=1536MiB, got %v", got)
	}
	if slices.Contains(got, "GOMEMLIMIT=4GiB") || slices.Contains(got, "GOGC=100") {
		t.Fatalf("host GOGC/GOMEMLIMIT leaked into plugin env: %v", got)
	}
	if !slices.Contains(got, "GOMAXPROCS=4") {
		t.Fatalf("expected inherited GOMAXPROCS=4 when unset, got %v", got)
	}

	// Verify SPACEWAVE_PLUGIN_* overrides take precedence cleanly.
	overridden := pluginProcessEnv([]string{
		"GOMEMLIMIT=4GiB",
		"GOMAXPROCS=8",
		PluginGOGCEnv + "=35",
		PluginGOMEMLIMITEnv + "=512MiB",
		PluginGOMAXPROCSEnv + "=2",
	})
	for _, want := range []string{"GOGC=35", "GOMEMLIMIT=512MiB", "GOMAXPROCS=2"} {
		if !slices.Contains(overridden, want) {
			t.Fatalf("expected %s in %v", want, overridden)
		}
	}
	if slices.Contains(overridden, "GOMAXPROCS=8") {
		t.Fatalf("host GOMAXPROCS leaked when plugin override was set: %v", overridden)
	}
}
