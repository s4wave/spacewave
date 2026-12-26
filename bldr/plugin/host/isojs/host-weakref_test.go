//go:build !goscript

package plugin_host_isojs_test

import (
	"strings"
	"testing"
	"time"
)

// TestIsoJsHostWeakReferences runs the weak references that GoScript's runtime
// creates while a plugin loads. A plugin compiled by GoScript cannot start on a
// host that lacks either global.
func TestIsoJsHostWeakReferences(t *testing.T) {
	// End the load with a known error once every reference works.
	run := runHostPlugin(t, `
const registry = new FinalizationRegistry(() => {});
const target = {name: 'kept'};
registry.register(target, 1, target);
const ref = new WeakRef(target);
if (ref.deref() !== target) throw new Error('deref lost a live target');
if (!registry.unregister(target)) throw new Error('unregister missed its token');
throw new Error('weak references work');
`, 0, 10*time.Second)
	if !run.returned || run.err == nil || !strings.Contains(run.err.Error(), "weak references work") {
		t.Fatalf("loading weak references = %v (returned %v)", run.err, run.returned)
	}
}
