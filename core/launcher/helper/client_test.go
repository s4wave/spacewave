//go:build !windows

package launcher_helper

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestNewLoadingClientReportsHelperExit requires a helper that exits before it
// connects to fail the start, whatever its exit status.
func TestNewLoadingClientReportsHelperExit(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{name: "success status", script: "#!/bin/sh\nexit 0\n"},
		{name: "failure status", script: "#!/bin/sh\nexit 3\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Install a helper that exits without opening the pipe.
			dir := t.TempDir()
			helper := filepath.Join(dir, "helper")
			if err := os.WriteFile(helper, []byte(tc.script), 0o700); err != nil {
				t.Fatal(err)
			}

			// Start the helper and require an error instead of a dead client.
			client, err := NewLoadingClient(t.Context(), logrus.NewEntry(logrus.New()), dir, helper, "")
			if err == nil {
				t.Fatalf("expected an error, got client with connection %v", client.conn)
			}
		})
	}
}
