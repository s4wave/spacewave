package os_sources_buildroot

import (
	"archive/tar"
	"bytes"
	"encoding/csv"
	"strings"
	"testing"

	os_sources "github.com/s4wave/spacewave/os/sources"
)

// TestAppendManifestToTarRejectsTruncatedArchive requires a damaged rootfs
// archive to fail instead of staging the entries before the damage.
func TestAppendManifestToTarRejectsTruncatedArchive(t *testing.T) {
	// Write a two-entry archive and cut it inside the second header.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range []string{"bin/busybox", "sbin/init"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: 4}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte("data")); err != nil {
			t.Fatal(err)
		}
	}
	truncated := buf.Bytes()[:1024+300]

	// Require the truncated archive to be refused.
	_, err := appendManifestToTar(truncated, "etc/manifest.csv", []byte("x"), os_sources.StageLimits{MaxFileBytes: 1 << 20})
	if err == nil {
		t.Fatal("expected a truncated archive to fail")
	}
}

// TestBuildManifestCSVQuotesLicenses requires a license list with commas to
// stay one field.
func TestBuildManifestCSVQuotesLicenses(t *testing.T) {
	// Stage the manifest of a package with two licenses.
	plan := []os_sources.PackageRecord{{Name: "zlib", Version: "1.3", License: "Zlib, MIT"}}
	raw, err := buildManifestCSV(plan)
	if err != nil {
		t.Fatal(err)
	}

	// Read the row back through a CSV parser.
	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[1][2] != "Zlib, MIT" {
		t.Fatalf("manifest rows = %q", rows)
	}
}

// TestParseListsKeepLinesAfterALongOne requires a line longer than a scanner's
// default buffer to hide nothing after it.
func TestParseListsKeepLinesAfterALongOne(t *testing.T) {
	long := strings.Repeat("x", 70*1024)
	if got := parseBR2Options([]byte("BR2_A=" + long + "\nBR2_B=y\n")); got["BR2_B"] != "y" {
		t.Errorf("BR2_B = %q, want y", got["BR2_B"])
	}
	if got := parsePackagesFileList([]byte("a,./" + long + "\nzlib,./lib/libz.so\n")); got["lib/libz.so"] != "zlib" {
		t.Errorf("lib/libz.so owner = %q, want zlib", got["lib/libz.so"])
	}
}
