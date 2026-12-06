package boot

import (
	"path/filepath"
	"testing"
)

// TestDirectDataMountDurable verifies atomic durable writes and path-escape
// rejection on a direct local filesystem /data mount.
func TestDirectDataMountDurable(t *testing.T) {
	// Open a direct data mount and write a nested record durably.
	mount, err := OpenDirectDataMount(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mount.WriteFileDurable("records/r1.txt", []byte("acknowledged-payload")); err != nil {
		t.Fatal(err)
	}
	got, err := mount.ReadFile("records/r1.txt")
	if err != nil || string(got) != "acknowledged-payload" {
		t.Fatalf("expected acknowledged-payload, got %q err=%v", string(got), err)
	}

	// Reject paths that attempt to escape the mount root.
	if err := mount.WriteFileDurable("../escape.txt", []byte("bad")); err == nil {
		t.Fatal("expected path-escape error")
	}
}
