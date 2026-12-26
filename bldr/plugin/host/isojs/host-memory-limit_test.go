//go:build !goscript

package plugin_host_isojs_test

import (
	"testing"
	"time"

	"github.com/pkg/errors"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
)

// TestIsoJsHostMemoryLimitError checks which failures the host reports as its
// memory limit: every run the VM ended for it, and no error a plugin throws,
// even with the same text.
func TestIsoJsHostMemoryLimitError(t *testing.T) {
	// The timer case keeps its module loading, so that nothing else ends the run.
	const fill = "const kept = []; for (;;) kept.push(new Uint8Array(1 << 20).fill(1));"
	for _, tc := range []struct {
		name   string
		script string
		limit  bool
	}{
		{"while loading", fill, true},
		{"inside a handler", "try {" + fill + "} catch {}", true},
		{"in a timer", "globalThis.os.setTimeout(() => {" + fill + "}, 1); await new Promise(() => {});", true},
		{"thrown text", "throw new Error('Execution exceeded its memory limit.')", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Run the plugin with the default heap limit until it fails.
			run := runHostPlugin(t, tc.script, 0, 30*time.Second)
			if !run.returned || run.err == nil {
				t.Fatalf("plugin result = %v (returned %v)", run.err, run.returned)
			}

			// Require the typed error exactly for the VM's own failure.
			var limitErr *plugin_host.MemoryLimitError
			if got := errors.As(run.err, &limitErr); got != tc.limit {
				t.Fatalf("memory limit error = %t, want %t: %v", got, tc.limit, run.err)
			}
		})
	}
}
