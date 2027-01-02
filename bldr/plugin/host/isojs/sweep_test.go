//go:build !goscript

package plugin_host_isojs

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/s4wave/isojs/engine"
)

// TestIsoJsBoundsOverflowAndTimerClamp verifies os.read/os.write reject
// integer-overflowing offset+length arguments without panicking and
// os.setTimeout/os.setInterval clamp overflowing delays instead of firing early.
func TestIsoJsBoundsOverflowAndTimerClamp(t *testing.T) {
	sess := engine.NewSession(io.Discard)
	rt := newPluginRuntime(t.Context(), sess, nil, &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{})

	// Overflowing off + length (2^62 + 2^62 wraps negative as int64) must return -22.
	val, err := sess.Eval(`
		const buf = new ArrayBuffer(16);
		const big = Math.pow(2, 62);
		const r1 = os.read(2, buf, big, big);
		const r2 = os.write(1, buf, big, big);
		const r3 = os.read(2, buf, NaN, 4);
		const r4 = os.write(1, buf, 0, Infinity);
		[r1, r2, r3, r4].join(",");
	`)
	if err != nil {
		t.Fatalf("eval bounds checks failed: %v", err)
	}
	if got := sess.VM().Text(val.Str()); got != "-22,-22,-22,-22" {
		t.Fatalf("expected -22,-22,-22,-22 for invalid bounds, got %q", got)
	}

	// Huge and infinite delays must schedule far in the future, never wrapping negative.
	_, err = sess.Eval(`
		os.setTimeout(() => {}, 1e20);
		os.setTimeout(() => {}, Infinity);
		os.setInterval(() => {}, 1e20);
	`)
	if err != nil {
		t.Fatalf("eval timers failed: %v", err)
	}
	if len(rt.timers.pending) != 3 {
		t.Fatalf("expected 3 pending timers, got %d", len(rt.timers.pending))
	}
	for i, tm := range rt.timers.pending {
		if time.Until(tm.due) < 24*time.Hour {
			t.Fatalf("timer %d wrapped negative or too short: until=%v", i, time.Until(tm.due))
		}
	}
}
