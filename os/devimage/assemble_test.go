package os_devimage_test

import (
	"archive/tar"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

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
		"parent traversal": {
			change: archive(&tar.Header{Name: "../outside", Mode: 0o644, Typeflag: tar.TypeReg}),
			want:   "escapes the archive root",
		},
		"absolute path": {
			change: archive(&tar.Header{Name: "/etc/evil", Mode: 0o644, Typeflag: tar.TypeReg}),
			want:   "is an absolute path",
		},
		"hard link traversal": {
			change: archive(&tar.Header{Name: "usr/bin/link", Linkname: "../outside", Typeflag: tar.TypeLink}),
			want:   "escapes the archive root",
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

// TestAssembleRefusesToolLinks checks that a link anywhere in the tools tree
// fails the build and that no content of its target reaches the image.
func TestAssembleRefusesToolLinks(t *testing.T) {
	// Keep a secret on the host, outside the tools tree.
	const secret = "host secret"
	outside := t.TempDir()
	for _, name := range []string{"secret", "blood"} {
		if err := os.WriteFile(filepath.Join(outside, name), []byte(secret), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		link   string
		target string
	}{
		"git":               {link: os_devimage.ToolGit, target: filepath.Join(outside, "secret")},
		"guest bridge":      {link: os_devimage.ToolGuestBridge, target: filepath.Join(outside, "secret")},
		"blood directory":   {link: os_devimage.ToolBlood, target: outside},
		"blood executable":  {link: os_devimage.ToolBlood + "/blood", target: filepath.Join(outside, "secret")},
		"library file":      {link: os_devimage.ToolBlood + "/std-store/core", target: filepath.Join(outside, "secret")},
		"library directory": {link: os_devimage.ToolBlood + "/std-store", target: outside},
		"inside the tree":   {link: os_devimage.ToolGit, target: os_devimage.ToolGuestBridge},
	} {
		t.Run(name, func(t *testing.T) {
			// Replace one entry of a tools directory with the link.
			dir := filepath.Join(t.TempDir(), "tools")
			if err := os.CopyFS(dir, devimagetest.Tools()); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(dir, tc.link)
			if err := os.RemoveAll(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.target, link); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close() //nolint:errcheck

			// Refuse it both confined to the directory and not.
			for kind, tools := range map[string]fs.FS{"root": root.FS(), "directory": os.DirFS(dir)} {
				f, image := devimagetest.New(t, "1"), t.TempDir()
				err := os_devimage.Assemble(t.Context(), logrus.NewEntry(logrus.New()), f.Lock, f.Fetch, tools, image, t.TempDir())
				if err == nil || !strings.Contains(err.Error(), "is not a ") {
					t.Errorf("%s: error = %v, want a refused link", kind, err)
				}
				requireNoSecret(t, image, secret)
			}
		})
	}
}

// requireNoSecret checks that no file below dir holds secret.
func requireNoSecret(t *testing.T, dir, secret string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		// Read each regular file.
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(name)
		if strings.Contains(string(data), secret) {
			t.Errorf("%s holds the host's file", name)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

// TestAssembleBldrAndSDKToolchain verifies that optional bldr and carried SDK
// entries install at /usr/bin/bldr and /sdk with the carried module symlink,
// and that all read-only root plugin-build and devcache mountpoints exist.
func TestAssembleBldrAndSDKToolchain(t *testing.T) {
	// Extend the fixture tools tree with bldr and a carried SDK tree.
	tools := fstest.MapFS{}
	baseTools := devimagetest.Tools().(fstest.MapFS)
	maps.Copy(tools, baseTools)
	tools[os_devimage.ToolBldr] = &fstest.MapFile{Data: []byte("bldr-bin"), Mode: 0o755}
	tools[os_devimage.ToolSDK] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
	tools[os_devimage.ToolSDK+"/bldr/dist/deps/package.json"] = &fstest.MapFile{Data: []byte(`{"name":"sdk"}`), Mode: 0o644}

	// Assemble the image and verify bldr, /sdk, module link, and mountpoints.
	dir := t.TempDir()
	f := devimagetest.New(t, "2")
	if err := os_devimage.Assemble(t.Context(), logrus.NewEntry(logrus.New()), f.Lock, f.Fetch, tools, dir, t.TempDir()); err != nil {
		t.Fatalf("Assemble with bldr and sdk: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "usr/bin/bldr")); err != nil || string(data) != "bldr-bin" {
		t.Fatalf("usr/bin/bldr = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "sdk/bldr/dist/deps/package.json")); err != nil || string(data) != `{"name":"sdk"}` {
		t.Fatalf("sdk package.json = %q, %v", data, err)
	}
	if target, err := os.Readlink(filepath.Join(dir, "sdk/vendor/github.com/s4wave/spacewave")); err != nil || target != "/sdk" {
		t.Fatalf("sdk spacewave symlink = %q, %v", target, err)
	}
	for _, mp := range []string{
		"workspace",
		"out",
		"sdk",
		"cache/go-build",
		"cache/go-mod",
		"cache/bun",
		"cache/bldr-web-pkgs",
	} {
		if info, err := os.Stat(filepath.Join(dir, mp)); err != nil || !info.IsDir() {
			t.Fatalf("mountpoint %s = %v, %v; want directory", mp, info, err)
		}
	}

	// Refuse a symlinked bldr executable in the tools tree.
	badTools := fstest.MapFS{}
	maps.Copy(badTools, baseTools)
	badTools[os_devimage.ToolBldr] = &fstest.MapFile{Data: []byte("/etc/passwd"), Mode: fs.ModeSymlink | 0o777}
	if err := os_devimage.Assemble(t.Context(), logrus.NewEntry(logrus.New()), f.Lock, f.Fetch, badTools, t.TempDir(), t.TempDir()); err == nil {
		t.Fatal("Assemble accepted symlinked bldr tool")
	}
}
