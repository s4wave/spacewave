package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestRunRefuses checks that a configuration that would expose the bridge or
// the token stops the start. The end to end test in cmd/duet-mail runs the
// program itself.
func TestRunRefuses(t *testing.T) {
	// Write one private and one readable token file.
	dir := t.TempDir()
	private, readable := filepath.Join(dir, "private"), filepath.Join(dir, "readable")
	if err := os.WriteFile(private, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readable, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(readable, 0o644); err != nil {
		t.Fatal(err)
	}

	// Start with one mistake at a time.
	log := logrus.New()
	log.SetOutput(io.Discard)
	args := []string{
		"--homeserver", "https://matrix.example.org", "--room", "!r:example.org", "--admin-user", "@a:example.org",
		"--public-url", "https://example.org/duet", "--state-dir", filepath.Join(dir, "state"),
	}
	for want, extra := range map[string][]string{
		"loopback":                {"--token-file", private, "--listen", "0.0.0.0:0"},
		"must have mode 0600":     {"--token-file", readable},
		"--token-file is require": {},
		"unexpected argument":     {"--token-file", private, "extra"},
	} {
		err := run(context.Background(), logrus.NewEntry(log), append(args[:len(args):len(args)], extra...))
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret-token") {
			t.Errorf("%q: %v", want, err)
		}
	}
}
