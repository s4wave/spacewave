package logfile

import (
	"testing"
)

func TestResolveRetentionClampsDurationOverflow(t *testing.T) {
	t.Parallel()

	// Huge day counts must not overflow int64 time.Duration into a negative cutoff.
	dur, warn := ResolveRetention("SPACEWAVE_LOG_RETENTION_DAYS", "200000")
	if warn != "" {
		t.Fatalf("unexpected warn = %q", warn)
	}
	if dur <= 0 {
		t.Fatalf("ResolveRetention overflowed to non-positive duration %v", dur)
	}
}
