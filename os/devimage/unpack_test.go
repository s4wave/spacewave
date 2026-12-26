package os_devimage

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// newTestUnpacker returns an unpacker into a temporary directory, and the
// directory.
func newTestUnpacker(t *testing.T) (*unpacker, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return newUnpacker(root), dir
}

// packTarGz packs files of size zero bytes at names.
func packTarGz(t *testing.T, size int64, names ...string) []byte {
	// Write each file.
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: size}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(make([]byte, size)); err != nil {
			t.Fatal(err)
		}
	}

	// Finish the archive.
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// packZip packs empty files at names.
func packZip(t *testing.T, names ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, name := range names {
		if _, err := zw.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// TestUnpackLimits checks that the archives of one image share its limits on
// decompressed bytes and on entries, and that entries the image leaves out count.
func TestUnpackLimits(t *testing.T) {
	const tarGz, zipped = ArtifactFormat_ARTIFACT_FORMAT_TAR_GZ, ArtifactFormat_ARTIFACT_FORMAT_ZIP
	type archive struct {
		format ArtifactFormat
		data   []byte
	}
	for name, tc := range map[string]struct {
		unread   int64
		entries  int
		archives []archive
		want     string
	}{
		"within": {
			unread: 1 << 20, entries: 4,
			archives: []archive{{tarGz, packTarGz(t, 1000, "keep/a", "keep/b")}, {zipped, packZip(t, "keep/c", "keep/d")}},
		},
		"large file left out": {
			unread: 1 << 20, entries: 100,
			archives: []archive{{tarGz, packTarGz(t, 2<<20, "drop/a", "keep/b")}},
			want:     "too many bytes",
		},
		"bytes across archives": {
			unread: 3 << 19, entries: 100,
			archives: []archive{{tarGz, packTarGz(t, 1<<20, "keep/a")}, {tarGz, packTarGz(t, 1<<20, "keep/b")}},
			want:     "too many bytes",
		},
		"tar entries": {
			unread: 1 << 20, entries: 2,
			archives: []archive{{tarGz, packTarGz(t, 0, "drop/a", "drop/b", "drop/c")}},
			want:     "too many entries",
		},
		"zip entries": {
			unread: 1 << 20, entries: 2,
			archives: []archive{{zipped, packZip(t, "drop/a", "drop/b", "drop/c")}},
			want:     "too many entries",
		},
		"entries across archives": {
			unread: 1 << 20, entries: 3,
			archives: []archive{{tarGz, packTarGz(t, 0, "keep/a", "keep/b")}, {zipped, packZip(t, "keep/c", "keep/d")}},
			want:     "too many entries",
		},
		"directories of one path": {
			unread: 1 << 20, entries: 50,
			archives: []archive{{tarGz, packTarGz(t, 0, "keep/"+strings.Repeat("d/", 100)+"a")}},
			want:     "too many entries",
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Unpack the archives into one image with small limits.
			u, _ := newTestUnpacker(t)
			u.unread, u.entries = tc.unread, tc.entries
			var err error
			for _, a := range tc.archives {
				if err = u.unpack(&Artifact{Format: a.format, Prefix: "keep"}, bytes.NewReader(a.data), int64(len(a.data))); err != nil {
					break
				}
			}

			// Require the expected limit.
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestUnpackZipRefusesTraversal checks that zip entries with absolute paths or
// parent traversal segments fail closed, even where the image leaves them out.
func TestUnpackZipRefusesTraversal(t *testing.T) {
	for name, want := range map[string]string{
		"dir/../../evil": "escapes the archive root",
		"keep/../evil":   "escapes the archive root",
		"/etc/evil":      "is an absolute path",
	} {
		t.Run(name, func(t *testing.T) {
			u, _ := newTestUnpacker(t)
			data := packZip(t, name)
			art := &Artifact{Format: ArtifactFormat_ARTIFACT_FORMAT_ZIP, Prefix: "keep"}
			err := u.unpack(art, bytes.NewReader(data), int64(len(data)))
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error = %v, want %q", err, want)
			}
		})
	}
}

// TestBoundedReader checks that a stream at its limit fails instead of ending.
func TestBoundedReader(t *testing.T) {
	left := int64(4)
	data, err := io.ReadAll(&boundedReader{src: strings.NewReader("archive"), left: &left})
	if string(data) != "arch" || err == nil {
		t.Errorf("read %q, %v", data, err)
	}
}

// TestBundleCertificatesLimit checks that the bundle stops at its limit, whether
// one certificate or all of them together exceed it.
func TestBundleCertificatesLimit(t *testing.T) {
	for name, sizes := range map[string][]int64{
		"one file":  {maxCertificateBytes + 1},
		"two files": {maxCertificateBytes, 1},
	} {
		t.Run(name, func(t *testing.T) {
			// Create sparse certificates.
			u, dir := newTestUnpacker(t)
			if err := u.mkdir(certificateDir, 0o755); err != nil {
				t.Fatal(err)
			}
			for i, size := range sizes {
				file := filepath.Join(dir, certificateDir, string(rune('a'+i))+".crt")
				if err := os.WriteFile(file, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Truncate(file, size); err != nil {
					t.Fatal(err)
				}
			}

			// Refuse them, and write no bundle.
			if err := u.bundleCertificates(); err == nil || !strings.Contains(err.Error(), "certificates are larger") {
				t.Errorf("error = %v", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, path.Join("etc", "ssl"))); err == nil {
				t.Error("wrote a bundle")
			}
		})
	}
}
