package logline

import (
	"bytes"
	"testing"

	"github.com/sirupsen/logrus"
)

func TestWriterBoundsPartialLineAndNilEntry(t *testing.T) {
	t.Parallel()

	// Write newline-free output above the partial buffer ceiling and verify it stays bounded.
	var out bytes.Buffer
	log := logrus.New()
	log.SetOutput(&out)
	log.SetLevel(logrus.DebugLevel)
	w := New(logrus.NewEntry(log), logrus.InfoLevel)

	if _, err := w.Write(bytes.Repeat([]byte("a"), 65536*3)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(w.buf) > 65536 {
		t.Fatalf("logline partial buffer grew to %d bytes, want <= 65536", len(w.buf))
	}
	if out.Len() == 0 {
		t.Fatal("expected partial chunks to be logged before newline")
	}

	// Nil logrus entry must not panic when logging a complete line.
	nilWriter := New(nil, logrus.InfoLevel)
	if _, err := nilWriter.Write([]byte("hello\n")); err != nil {
		t.Fatalf("Write nil entry: %v", err)
	}
}
