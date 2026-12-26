package forge_hostaccess

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWritePathsRejectTempDirAndAncestors(t *testing.T) {
	tmpDir := filepath.Clean(os.TempDir())
	allowedDir := t.TempDir()

	// Create a symlink pointing to os.TempDir().
	linkDir := t.TempDir()
	tmpLink := filepath.Join(linkDir, "tmp-link")
	if err := os.Symlink(tmpDir, tmpLink); err != nil {
		t.Fatal(err)
	}

	// FromEnv must strip "/", os.TempDir(), and a symlink to os.TempDir(),
	// while keeping a dedicated subdirectory strictly below os.TempDir().
	t.Setenv(EnvWritePaths, strings.Join([]string{
		string(filepath.Separator),
		tmpDir,
		tmpLink,
		allowedDir,
	}, string(os.PathListSeparator)))
	p := FromEnv()

	if err := p.CheckWrite(allowedDir); err != nil {
		t.Fatalf("CheckWrite(%q) = %v, want nil", allowedDir, err)
	}
	for _, forbidden := range []string{string(filepath.Separator), tmpDir, tmpLink} {
		if err := p.CheckWrite(forbidden); !errors.Is(err, ErrDenied) {
			t.Fatalf("FromEnv CheckWrite(%q) = %v, want ErrDenied", forbidden, err)
		}
	}

	// Even a directly constructed Policy must refuse os.TempDir() and its ancestors.
	direct := &Policy{WritePaths: []string{string(filepath.Separator), tmpDir, tmpLink, allowedDir}}
	for _, forbidden := range []string{string(filepath.Separator), tmpDir, tmpLink} {
		if err := direct.CheckWrite(forbidden); !errors.Is(err, ErrDenied) {
			t.Fatalf("direct Policy CheckWrite(%q) = %v, want ErrDenied", forbidden, err)
		}
	}
}
