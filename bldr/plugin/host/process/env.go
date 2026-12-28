package plugin_host_process

import "strings"

const (
	// PluginGOGCEnv overrides the default GOGC passed to native plugin children.
	PluginGOGCEnv = "SPACEWAVE_PLUGIN_GOGC"
	// PluginGOMEMLIMITEnv overrides the default GOMEMLIMIT passed to native plugin children.
	PluginGOMEMLIMITEnv = "SPACEWAVE_PLUGIN_GOMEMLIMIT"
	// PluginGOMAXPROCSEnv overrides GOMAXPROCS passed to native plugin children when set.
	PluginGOMAXPROCSEnv = "SPACEWAVE_PLUGIN_GOMAXPROCS"

	// defaultPluginGOGC sizes a plugin's heap in normal use.
	defaultPluginGOGC = "50"
	// defaultPluginGOMEMLIMIT backs up GOGC when a plugin's heap grows without
	// bound. Go collects continuously once live memory nears the limit, on up
	// to half the cores, so it must exceed what GOGC allows the largest live
	// set. Six running agent sessions have held 1.2 GiB live, which GOGC lets
	// grow to 1.8 GiB, and the runtime's own memory and fragmentation took
	// another 0.4 GiB. A smaller live set never reaches the limit, so raising
	// it costs such a plugin no memory.
	defaultPluginGOMEMLIMIT = "2560MiB"
)

// pluginProcessEnv builds a native plugin child environment from base plus extra.
// It replaces any inherited host GOGC and GOMEMLIMIT with tunable plugin defaults
// so a daemon running with a large GOMEMLIMIT does not hand that same ceiling to
// every plugin child process.
func pluginProcessEnv(base []string, extra ...string) []string {
	// Read any host-supplied plugin runtime overrides and strip host GC limits.
	gogc := defaultPluginGOGC
	memLimit := defaultPluginGOMEMLIMIT
	maxProcs := ""
	out := make([]string, 0, len(base)+len(extra)+3)
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			out = append(out, entry)
			continue
		}
		switch k {
		case "GOGC", "GOMEMLIMIT":
			continue
		case PluginGOGCEnv:
			if v != "" {
				gogc = v
			}
			out = append(out, entry)
		case PluginGOMEMLIMITEnv:
			if v != "" {
				memLimit = v
			}
			out = append(out, entry)
		case PluginGOMAXPROCSEnv:
			if v != "" {
				maxProcs = v
			}
			out = append(out, entry)
		default:
			out = append(out, entry)
		}
	}

	// Strip inherited GOMAXPROCS only when an explicit plugin override is set.
	if maxProcs != "" {
		filtered := out[:0]
		for _, entry := range out {
			if strings.HasPrefix(entry, "GOMAXPROCS=") {
				continue
			}
			filtered = append(filtered, entry)
		}
		out = append(filtered, "GOMAXPROCS="+maxProcs)
	}

	// Append bounded Go runtime limits and caller-provided plugin variables.
	out = append(out, "GOGC="+gogc, "GOMEMLIMIT="+memLimit)
	return append(out, extra...)
}
