package forge_lib_docker

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestExecuteRetainsLogTail checks a container that prints more than a log
// entry holds still completes, with the end of its output retained whole.
func TestExecuteRetainsLogTail(t *testing.T) {
	// Print 12 MiB of a three byte character, then a last line.
	output := append(bytes.Repeat([]byte("☃"), 4<<20), "done\n"...)
	runner := &recordingRunner{outputs: map[string][]byte{
		"create": []byte("container-123\n"),
		"wait":   []byte("0\n"),
		"logs":   output,
	}}
	ctrl := NewController(nil, nil, &Config{Image: "go:latest", MilliCpu: 1000, MemoryBytes: 1 << 20}, &recordingAdmission{name: "test-runtime"}, nil)
	ctrl.runner = runner
	handle := &recordingExecHandle{}
	ctrl.handle = handle
	if err := ctrl.Execute(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Check the entry is bounded, whole and says what it lacks.
	if len(handle.logs) != 1 {
		t.Fatalf("retained %d entries, want 1", len(handle.logs))
	}
	got := handle.logs[0].message
	if len(got) > 2<<20 || !utf8.ValidString(got) {
		t.Fatalf("retained %d bytes, valid UTF-8 %v", len(got), utf8.ValidString(got))
	}
	if !strings.HasSuffix(got, "☃done\n") || !strings.Contains(got[:64], "earlier bytes dropped") {
		t.Fatalf("retained %q ... %q", got[:64], got[len(got)-16:])
	}
}
