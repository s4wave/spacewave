//go:build !js

package git_cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v6/plumbing/filemode"
)

// TestReadContentLimit checks that a read stops one byte past its limit.
func TestReadContentLimit(t *testing.T) {
	// Write a file of five bytes.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Read it with limits around its size.
	for limit, want := range map[int64]string{2: "123", 4: "12345", 5: "12345", 9: "12345"} {
		content, err := readContentLimit(root, "file", uint32(filemode.Regular), limit)
		if err != nil || string(content) != want {
			t.Fatalf("limit %d read %q, %v, want %q", limit, content, err, want)
		}
	}
}

// TestCheckPath checks the names that a checkout may not write.
func TestCheckPath(t *testing.T) {
	for name, valid := range map[string]bool{
		"a/b": true, ".gitignore": true, "git~10": true,
		"": false, "/a": false, "a//b": false, "../a": false, "a/./b": false,
		".git/config": false, "sub/.GIT/x": false, "git~1/config": false, "sub/GIT~1": false, "a\x00b": false,
	} {
		if err := checkPath(name); (err == nil) != valid {
			t.Errorf("checkPath(%q) = %v, want valid = %v", name, err, valid)
		}
	}
}
