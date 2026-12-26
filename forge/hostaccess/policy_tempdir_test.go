package forge_hostaccess

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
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

// TestWritePathsRejectRelativeTempDir checks that a relative TMPDIR is compared
// as the directory it names.
func TestWritePathsRejectRelativeTempDir(t *testing.T) {
	// Work beside a temp dir named by a relative path.
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not read TMPDIR")
	}
	root := t.TempDir()
	jobs, sibling := filepath.Join(root, "jobs"), filepath.Join(root, "sibling")
	if err := os.Mkdir(jobs, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	t.Setenv("TMPDIR", "jobs")

	// Refuse it and the directory that holds it, and grant its sibling.
	p := &Policy{WritePaths: []string{root, jobs, sibling}}
	for _, path := range []string{root, jobs} {
		if err := p.CheckWrite(path); !errors.Is(err, ErrDenied) || !isTempDirOrAncestor(path) {
			t.Errorf("CheckWrite(%q) = %v, want ErrDenied for the temp dir", path, err)
		}
	}
	if isTempDirOrAncestor(sibling) {
		t.Errorf("%q is taken for the temp dir or an ancestor of it", sibling)
	}
}

// TestHoldsPath compares paths with and without case.
func TestHoldsPath(t *testing.T) {
	for _, tc := range []struct {
		dir, path   string
		exact, fold bool
	}{
		{"/", "/private/tmp", true, true},
		{"/private", "/private/tmp", true, true},
		{"/private/tmp", "/private/tmp", true, true},
		{"/PRIVATE", "/private/tmp", false, true},
		{"/Private/TMP", "/private/tmp", false, true},
		{"/private/tmp/job", "/private/tmp", false, false},
		{"/PRIV", "/private/tmp", false, false},
		{"/private/tmp", "/private/tmp2", false, false},
	} {
		dir, path := filepath.FromSlash(tc.dir), filepath.FromSlash(tc.path)
		if got := holdsPath(dir, path, false); got != tc.exact {
			t.Errorf("holdsPath(%q, %q) = %v, want %v", dir, path, got, tc.exact)
		}
		if got := holdsPath(dir, path, true); got != tc.fold {
			t.Errorf("holdsPath(%q, %q) without case = %v, want %v", dir, path, got, tc.fold)
		}
	}
}
