//go:build !js

package devtool

import (
	"testing"
	"unicode/utf8"

	"github.com/sirupsen/logrus"
)

// TestSandboxLogHookTruncatesUTF8Safely verifies Fire truncates messages at a
// valid UTF-8 rune boundary and handles non-positive limits without panicking.
func TestSandboxLogHookTruncatesUTF8Safely(t *testing.T) {
	// Byte 5 lands inside the 4-byte emoji rune after "abc".
	hook := newSandboxLogHook(10, 5)
	if err := hook.Fire(&logrus.Entry{Level: logrus.InfoLevel, Message: "abc🔥def"}); err != nil {
		t.Fatal(err)
	}
	snap := hook.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(snap))
	}
	msg := snap[0].GetMessage()
	if !utf8.ValidString(msg) {
		t.Fatalf("truncated message is invalid UTF-8: %x", msg)
	}
	if msg != "abc" {
		t.Fatalf("expected %q, got %q", "abc", msg)
	}

	// Negative maxMessageBytes must not panic.
	negHook := newSandboxLogHook(10, -1)
	if err := negHook.Fire(&logrus.Entry{Level: logrus.InfoLevel, Message: "hello"}); err != nil {
		t.Fatal(err)
	}
	if got := negHook.Snapshot()[0].GetMessage(); got != "" {
		t.Fatalf("expected empty message for negative limit, got %q", got)
	}
}
