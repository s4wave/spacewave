package os_devimage_test

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"testing"

	os_devimage "github.com/s4wave/spacewave/os/devimage"
	"github.com/s4wave/spacewave/os/devimage/devimagetest"
	"github.com/sirupsen/logrus"
)

// assemble builds the fixture's image and returns its root directory.
func assemble(t *testing.T, f *devimagetest.Fixture) (string, error) {
	t.Helper()
	dir := t.TempDir()
	return dir, os_devimage.Assemble(t.Context(), logrus.NewEntry(logrus.New()), f.Lock, f.Fetch, devimagetest.Tools(), dir, t.TempDir())
}

// TestDefaultLock checks the lock this repository ships.
func TestDefaultLock(t *testing.T) {
	lock, err := os_devimage.DefaultLock()
	if err != nil {
		t.Fatal(err)
	}
	if lock.GetArch() != "amd64" || lock.GetArtifacts()[0].GetName() != "base-files" {
		t.Errorf("lock of %s starts with %s", lock.GetArch(), lock.GetArtifacts()[0].GetName())
	}
}

// TestAssemble checks where the image's files go: packages at the root,
// toolchains below their targets, tools in place, and the setup of Debian's
// maintainer scripts done.
func TestAssemble(t *testing.T) {
	// Build the image.
	dir, err := assemble(t, devimagetest.New(t, "1"))
	if err != nil {
		t.Fatal(err)
	}

	// Read each file through the links that lead to it.
	for name, want := range map[string]string{
		"usr/bin/cc":                        "gcc",
		"usr/bin/c++":                       "g++",
		"usr/bin/awk":                       "mawk",
		"usr/bin/which":                     "which",
		"usr/bin/git":                       "git wrapper",
		"usr/libexec/spacewave/git":         "real git",
		"usr/bin/spacewave-guestbridge":     "guest bridge",
		"opt/blood/blood":                   "blood",
		"opt/blood/std-store/core":          "library",
		"usr/local/bin/go":                  "go/bin/go",
		"usr/local/bin/bunx":                "bun",
		"etc/ssl/certs/ca-certificates.crt": "certificate a\ncertificate b\n",
		"etc/passwd":                        "root:*:0:0:root:/root:/bin/bash\n",
		"usr/share/version":                 "1",
	} {
		if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(data) != want {
			t.Errorf("%s = %q, %v", name, data, err)
		}
	}
	if target, err := os.Readlink(filepath.Join(dir, "usr/local/bin/blood")); err != nil || target != "/opt/blood/blood" {
		t.Errorf("blood link = %q, %v", target, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "etc/os-release")); err != nil || !strings.Contains(string(data), "ID=spacewave") {
		t.Errorf("os-release = %q, %v", data, err)
	}

	// Leave out what lies outside a prefix.
	if _, err := os.Lstat(filepath.Join(dir, "usr/local/go/elsewhere")); err == nil {
		t.Error("a file outside the prefix was unpacked")
	}
}

// TestAssembleRefuses checks that a changed download, a second owner of a file and
// a hostile archive fail the build, and that none of them writes outside the
// image.
func TestAssembleRefuses(t *testing.T) {
	// Name a file outside every image.
	outside := filepath.Join(t.TempDir(), "outside")
	archive := func(entries ...*tar.Header) func(*testing.T, *devimagetest.Fixture) {
		return func(t *testing.T, f *devimagetest.Fixture) {
			f.Add(t, &os_devimage.Artifact{Name: "extra", Format: os_devimage.ArtifactFormat_ARTIFACT_FORMAT_TAR_GZ}, devimagetest.TarGz(t, entries...))
		}
	}
	for name, tc := range map[string]struct {
		change func(*testing.T, *devimagetest.Fixture)
		want   string
	}{
		"changed download": {
			change: func(_ *testing.T, f *devimagetest.Fixture) {
				f.Lock.Artifacts[1].Sha256 = f.Lock.Artifacts[0].Sha256
			},
			want: "sha256 is",
		},
		"plain http": {
			change: func(_ *testing.T, f *devimagetest.Fixture) { f.Lock.Artifacts[0].Url = "http://downloads.example/base" },
			want:   "not an https URL",
		},
		"second owner": {
			change: archive(&tar.Header{Name: "usr/bin/gcc", Mode: 0o755, Typeflag: tar.TypeReg}),
			want:   "already supplies",
		},
		"write through an absolute link": {
			change: archive(
				&tar.Header{Name: "escape", Linkname: filepath.Dir(outside), Typeflag: tar.TypeSymlink},
				&tar.Header{Name: "escape/outside", Mode: 0o644, Typeflag: tar.TypeReg},
			),
			want: "escape",
		},
		"write through a relative link": {
			change: archive(
				&tar.Header{Name: "escape", Linkname: strings.Repeat("../", 20) + filepath.Dir(outside), Typeflag: tar.TypeSymlink},
				&tar.Header{Name: "escape/outside", Mode: 0o644, Typeflag: tar.TypeReg},
			),
			want: "escape",
		},
		"device": {
			change: archive(&tar.Header{Name: "dev/sda", Typeflag: tar.TypeBlock}),
			want:   "unsupported entry type",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := devimagetest.New(t, "1")
			tc.change(t, f)
			if _, err := assemble(t, f); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if _, err := os.Lstat(outside); err == nil {
				t.Error("the archive wrote outside the image")
			}
		})
	}
}
