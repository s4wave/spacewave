package forge_lib_util_inputfs

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFile checks that File accepts only a regular file reached without a
// symbolic link.
func TestFile(t *testing.T) {
	// Lay out a tree with links beside a file outside it.
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{secret, filepath.Join(dir, "file"), filepath.Join(dir, "sub", "file")} {
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{
		"link":     secret,
		"dirlink":  outside,
		"inside":   "file",
		"dangling": "none",
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skipf("no symbolic links: %v", err)
		}
	}

	// Compare each name's answer.
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"file", true},
		{"sub/file", true},
		{"sub", false},
		{"missing", false},
		{"link", false},
		{"dirlink/secret", false},
		{"inside", false},
		{"dangling", false},
		{"../" + filepath.Base(outside) + "/secret", false},
		{secret, false},
		{"", false},
	} {
		path, err := File(dir, tc.name)
		if (err == nil) != tc.ok {
			t.Errorf("File(%q) = %q, %v", tc.name, path, err)
		}
		if tc.ok && path != filepath.Join(dir, filepath.FromSlash(tc.name)) {
			t.Errorf("File(%q) = %q", tc.name, path)
		}
	}
}

// TestValidateName accepts plain names and refuses ones that would leave the
// checkout root or add to a runtime's option list.
func TestValidateName(t *testing.T) {
	for _, name := range []string{"boot", "a b", "tools-1.2", "x=1"} {
		if err := ValidateName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", ".git", "a/b", "a\\b", "x,path=.", "a\nb", "a\x00b", "a\x7f"} {
		if err := ValidateName(name); err == nil {
			t.Errorf("%q: name was accepted", name)
		}
	}
}
