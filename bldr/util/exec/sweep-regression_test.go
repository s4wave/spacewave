package exec

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
)

func TestLogWriterBoundsUnterminatedLine(t *testing.T) {
	t.Parallel()

	// Configure a debug logger capturing emitted lines into a buffer.
	var out bytes.Buffer
	log := logrus.New()
	log.SetOutput(&out)
	log.SetLevel(logrus.DebugLevel)
	w := NewLogWriter(logrus.NewEntry(log), logrus.DebugLevel)

	// Write 3x the partial-line ceiling with no newline and confirm buf stays bounded.
	chunk := bytes.Repeat([]byte("x"), 65536*3)
	if _, err := w.Write(chunk); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(w.buf) > 65536 {
		t.Fatalf("partial buffer grew to %d bytes without newline, want <= 65536", len(w.buf))
	}
	if out.Len() == 0 {
		t.Fatal("expected partial chunks to be flushed before a newline arrived")
	}
}

func TestLogWriterFlushHandlesNilEntryAndTrimsCR(t *testing.T) {
	t.Parallel()

	// Flush on a nil-entry writer must not panic.
	nilWriter := NewLogWriter(nil, logrus.DebugLevel)
	if _, err := nilWriter.Write([]byte("partial")); err != nil {
		t.Fatalf("Write(nil entry): %v", err)
	}
	nilWriter.Flush()

	// Flush on a disabled level must respect IsLevelEnabled and trim CR when enabled.
	var out bytes.Buffer
	log := logrus.New()
	log.SetOutput(&out)
	log.SetLevel(logrus.ErrorLevel)
	disabled := NewLogWriter(logrus.NewEntry(log), logrus.DebugLevel)
	_, _ = disabled.Write([]byte("hidden"))
	disabled.Flush()
	if out.Len() != 0 {
		t.Fatalf("Flush bypassed level check: wrote %q", out.String())
	}

	// Enabled Flush trims trailing carriage return like Write does.
	log.SetLevel(logrus.InfoLevel)
	log.SetOutput(&out)
	enabled := NewLogWriter(logrus.NewEntry(log), logrus.InfoLevel)
	_, _ = enabled.Write([]byte("tail\r"))
	enabled.Flush()
	if strings.Contains(out.String(), `\r`) || strings.Contains(out.String(), "\r") {
		t.Fatalf("Flush preserved trailing CR in %q", out.String())
	}
	_ = io.Discard
}
