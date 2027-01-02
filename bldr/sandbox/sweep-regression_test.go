package bldr_sandbox

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeLogsPreservesValidUTF8WhenTruncating(t *testing.T) {
	t.Parallel()

	// Truncating a multi-byte UTF-8 message must back up to a rune boundary.
	msg := strings.Repeat("é", 10) // 20 bytes, 2 bytes per rune.
	logs := sanitizeLogs([]*SandboxBuildLog{{Level: "info", Message: msg}}, BundleLimits{
		MaxLogEntries:      10,
		MaxLogMessageBytes: 5,
	})
	if len(logs) != 1 {
		t.Fatalf("expected 1 log entry, got %d", len(logs))
	}
	if !utf8.ValidString(logs[0].GetMessage()) {
		t.Fatalf("truncated log message is invalid UTF-8: %q", logs[0].GetMessage())
	}
	if len(logs[0].GetMessage()) != 4 {
		t.Fatalf("truncated log length = %d, want 4", len(logs[0].GetMessage()))
	}
}
