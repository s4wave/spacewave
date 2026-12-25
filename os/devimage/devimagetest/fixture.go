// Package devimagetest supplies a development image small enough for tests.
package devimagetest

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/pkg/errors"
	os_devimage "github.com/s4wave/spacewave/os/devimage"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
)

// Fixture serves the downloads of a lock it builds.
type Fixture struct {
	// Lock pins the downloads.
	Lock *os_devimage.Lock
	// downloads holds each download by URL.
	downloads map[string][]byte
}

// New returns a lock whose image has one stand-in file for everything Assemble
// needs. The file /usr/share/version holds version.
func New(t testing.TB, version string) *Fixture {
	// Pack the base system as Debian packages.
	t.Helper()
	f := &Fixture{Lock: &os_devimage.Lock{Arch: "amd64"}, downloads: make(map[string][]byte)}
	f.addDeb(t, "base-files", map[string][]byte{
		"usr/bin/mawk":                            []byte("mawk"),
		"usr/lib/os-release":                      []byte("ID=debian\n"),
		"usr/share/base-passwd/passwd.master":     []byte("root:*:0:0:root:/root:/bin/bash\n"),
		"usr/share/base-passwd/group.master":      []byte("root:*:0:\n"),
		"usr/share/ca-certificates/mozilla/A.crt": []byte("certificate a\n"),
		"usr/share/ca-certificates/mozilla/B.crt": []byte("certificate b\n"),
		"usr/share/version":                       []byte(version),
	}, map[string]string{"bin": "usr/bin", "etc/os-release": "../usr/lib/os-release"})
	f.addDeb(t, "programs", map[string][]byte{
		"bin/gcc":                   []byte("gcc"),
		"usr/bin/g++":               []byte("g++"),
		"usr/bin/which.debianutils": []byte("which"),
		"usr/bin/git":               []byte("real git"),
	}, nil)

	// Pack the toolchains as their publishers do.
	f.Add(t, &os_devimage.Artifact{
		Name: "go", Format: os_devimage.ArtifactFormat_ARTIFACT_FORMAT_TAR_GZ, Prefix: "go", Target: "usr/local/go",
	}, TarGz(t,
		&tar.Header{Name: "go/bin/go", Mode: 0o755, Typeflag: tar.TypeReg},
		&tar.Header{Name: "go/bin/gofmt", Mode: 0o755, Typeflag: tar.TypeReg},
		&tar.Header{Name: "elsewhere", Mode: 0o644, Typeflag: tar.TypeReg},
	))

	// Bun comes as a zip archive.
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	header := &zip.FileHeader{Name: "bun-linux/bun"}
	header.SetMode(0o755)
	w, err := zw.CreateHeader(header)
	if err == nil {
		_, err = io.WriteString(w, "bun")
	}
	if err = errors.Wrap(err, "pack bun"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	// Install it as a program.
	f.Add(t, &os_devimage.Artifact{
		Name: "bun", Format: os_devimage.ArtifactFormat_ARTIFACT_FORMAT_ZIP, Prefix: "bun-linux", Target: "usr/local/bin",
	}, archive.Bytes())
	return f
}

// Add appends a to the lock with the digest and URL of data, which Fetch serves.
func (f *Fixture) Add(t testing.TB, a *os_devimage.Artifact, data []byte) {
	// Pin the bytes, then serve them.
	t.Helper()
	sum := sha256.Sum256(data)
	a.Url, a.Sha256 = "https://downloads.example/"+a.GetName(), hex.EncodeToString(sum[:])
	f.downloads[a.GetUrl()] = data
	f.Lock.Artifacts = append(f.Lock.Artifacts, a)
}

// addDeb adds a Debian package.
func (f *Fixture) addDeb(t testing.TB, name string, files map[string][]byte, links map[string]string) {
	// Pack it, and pin the archive.
	t.Helper()
	deb, err := os_sources_debian.BuildDebArchive("Package: "+name+"\nVersion: 1\nArchitecture: amd64\n", nil, files, links)
	if err != nil {
		t.Fatal(err)
	}
	f.Add(t, &os_devimage.Artifact{Name: name, Version: "1", Format: os_devimage.ArtifactFormat_ARTIFACT_FORMAT_DEB}, deb)
}

// Fetch serves the downloads.
func (f *Fixture) Fetch(_ context.Context, url string) (io.ReadCloser, error) {
	data, ok := f.downloads[url]
	if !ok {
		return nil, errors.Errorf("no download %s", url)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// Tools returns a tools tree.
func Tools() fs.FS {
	return fstest.MapFS{
		os_devimage.ToolGit:                       {Data: []byte("git wrapper"), Mode: 0o755},
		os_devimage.ToolGuestBridge:               {Data: []byte("guest bridge"), Mode: 0o755},
		os_devimage.ToolBlood:                     {Mode: fs.ModeDir | 0o755},
		os_devimage.ToolBlood + "/blood":          {Data: []byte("blood"), Mode: 0o755},
		os_devimage.ToolBlood + "/std-store":      {Mode: fs.ModeDir | 0o755},
		os_devimage.ToolBlood + "/std-store/core": {Data: []byte("library"), Mode: 0o644},
	}
}

// TarGz packs entries, each file holding its own name.
func TarGz(t testing.TB, entries ...*tar.Header) []byte {
	// Write each entry.
	t.Helper()
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for _, hdr := range entries {
		if hdr.Typeflag == tar.TypeReg {
			hdr.Size = int64(len(hdr.Name))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := io.WriteString(tw, hdr.Name); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Finish the archive.
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}
