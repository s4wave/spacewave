package unixfs_world

import (
	"errors"
	"testing"

	"github.com/sirupsen/logrus"
	logrus_test "github.com/sirupsen/logrus/hooks/test"
)

// TestFSWriterFilesystemErrorLogged checks FilesystemError leaves a log entry
// naming the error and the object instead of discarding it.
func TestFSWriterFilesystemErrorLogged(t *testing.T) {
	// Build a writer that logs to a capturing logger.
	logger, hook := logrus_test.NewNullLogger()
	w := NewFSWriter(nil, "test/fs-obj", FSType_FSType_FS_NODE, "")
	w.SetLogger(logrus.NewEntry(logger))

	// Report an internal error as a filesystem cursor does.
	cause := errors.New("read node failed")
	w.FilesystemError(cause)

	// Verify one warning carries the error and the object key.
	entries := hook.AllEntries()
	if len(entries) != 1 {
		t.Fatalf("logged %d entries, want 1", len(entries))
	}
	e := entries[0]
	if e.Level != logrus.WarnLevel {
		t.Fatalf("level = %v, want warn", e.Level)
	}
	if got, _ := e.Data[logrus.ErrorKey].(error); !errors.Is(got, cause) {
		t.Fatalf("logged error = %v, want %v", e.Data[logrus.ErrorKey], cause)
	}
	if got := e.Data["object-key"]; got != "test/fs-obj" {
		t.Fatalf("object-key = %v, want test/fs-obj", got)
	}
}

// TestFSWriterFilesystemErrorNil checks a nil error is not logged.
func TestFSWriterFilesystemErrorNil(t *testing.T) {
	// Report a nil error to a writer with a capturing logger.
	logger, hook := logrus_test.NewNullLogger()
	w := NewFSWriter(nil, "test/fs-obj", FSType_FSType_FS_NODE, "")
	w.SetLogger(logrus.NewEntry(logger))
	w.FilesystemError(nil)

	// Verify nothing was logged.
	if n := len(hook.AllEntries()); n != 0 {
		t.Fatalf("logged %d entries for a nil error, want 0", n)
	}
}

// TestFSWriterFilesystemErrorWithoutLogger checks the writer does not panic
// when no logger was set.
func TestFSWriterFilesystemErrorWithoutLogger(t *testing.T) {
	w := NewFSWriter(nil, "test/fs-obj", FSType_FSType_FS_NODE, "")
	w.FilesystemError(errors.New("read node failed"))
}

// TestNewFSCursorWithWriterSetsLogger checks the writer built with a cursor
// reports to the cursor's logger.
func TestNewFSCursorWithWriterSetsLogger(t *testing.T) {
	// Build a writer-backed cursor with a capturing logger.
	logger, hook := logrus_test.NewNullLogger()
	_, w := NewFSCursorWithWriter(t.Context(), logrus.NewEntry(logger), nil, "test/fs-obj", FSType_FSType_FS_NODE, "")

	// Report an error through the writer.
	w.FilesystemError(errors.New("boom"))

	// Verify the cursor's logger received it.
	if n := len(hook.AllEntries()); n != 1 {
		t.Fatalf("logged %d entries, want 1", n)
	}
}
