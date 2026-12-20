//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"testing"

	os_flash "github.com/s4wave/spacewave/os/flash"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

func TestOSConfigEditParsingAndWorkspaceFields(t *testing.T) {
	t.Parallel()

	// Verify prefix-based domain inference for Buildroot and Linux edits and resets.
	edits, domains, err := parseOSConfigEdits(
		[]string{"BR2_PACKAGE_JQ=y", "CONFIG_WIREGUARD=m"},
		[]string{"BR2_PACKAGE_VIM"},
		"",
	)
	if err != nil {
		t.Fatalf("parseOSConfigEdits: %v", err)
	}
	if len(edits) != 3 {
		t.Fatalf("edits len = %d, want 3", len(edits))
	}
	if edits[0].GetDomain() != os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT || edits[0].GetValue() != "y" {
		t.Fatalf("unexpected edit[0]: %+v", edits[0])
	}
	if edits[1].GetDomain() != os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX || edits[1].GetValue() != "m" {
		t.Fatalf("unexpected edit[1]: %+v", edits[1])
	}
	if !edits[2].GetReset_() || edits[2].GetSymbolName() != "BR2_PACKAGE_VIM" {
		t.Fatalf("unexpected reset edit[2]: %+v", edits[2])
	}
	if len(domains) != 2 {
		t.Fatalf("domains = %v, want 2 domains", domains)
	}

	// Verify malformed --set expressions fail with an actionable error.
	if _, _, err := parseOSConfigEdits([]string{"BR2_PACKAGE_JQ"}, nil, ""); err == nil {
		t.Fatal("expected error for missing =VALUE in --set")
	}

	// Verify workspace field edits update board and downloads mode cleanly.
	ws := &os_workspace.SkiffOSWorkspace{
		Board:         "intel/x64",
		DownloadsMode: os_workspace.DownloadsMode_DOWNLOADS_MODE_FIXED_SNAPSHOT,
	}
	changes, err := applyWorkspaceFieldEdits(ws, osConfigEditOptions{
		board:         "pi/4",
		downloadsMode: "shared",
	})
	if err != nil {
		t.Fatalf("applyWorkspaceFieldEdits: %v", err)
	}
	if len(changes) != 2 || ws.GetBoard() != "pi/4" || ws.GetDownloadsMode() != os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE {
		t.Fatalf("unexpected workspace edits: changes=%v ws=%+v", changes, ws)
	}
	if _, err := applyWorkspaceFieldEdits(ws, osConfigEditOptions{downloadsMode: "bogus"}); err == nil {
		t.Fatal("expected error for invalid --downloads-mode")
	}
}

func TestOSFlashClassificationSafetyAndDisposableWrite(t *testing.T) {
	t.Parallel()

	// Verify artifact classification distinguishes disk images from kernels, archives, and metadata.
	cases := []struct {
		path      string
		kind      osFlashArtifactKind
		flashable bool
	}{
		{"sdcard.img", osFlashKindDiskImage, true},
		{"images/skiffos.raw", osFlashKindDiskImage, true},
		{"bzImage", osFlashKindKernel, false},
		{"rootfs.cpio.lz4", osFlashKindRootfsArchive, false},
		{"manifest.json", osFlashKindMetadata, false},
	}
	for _, tc := range cases {
		kind, flashable := classifyOSFlashArtifact(tc.path)
		if kind != tc.kind || flashable != tc.flashable {
			t.Errorf("classifyOSFlashArtifact(%q) = (%s, %v), want (%s, %v)", tc.path, kind, flashable, tc.kind, tc.flashable)
		}
	}

	// Verify physical /dev/* block devices and malformed paths are refused.
	for _, bad := range []string{"/dev/disk4", "/dev/sda", "/dev/rdisk2", "../escape.img", ""} {
		if _, err := validateSafeFlashTargetFile(bad, 1<<20); err == nil {
			t.Errorf("expected refusal for unsafe target %q", bad)
		}
	}

	// Verify writing to a disposable image file produces a matching SHA-256 readback.
	payload := bytes.Repeat([]byte("skiffos-verified-image-block-"), 1024)
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])
	targetPath := filepath.Join(t.TempDir(), "disposable-card.img")
	dev, err := validateSafeFlashTargetFile(targetPath, int64(len(payload)+4096))
	if err != nil {
		t.Fatalf("validateSafeFlashTargetFile: %v", err)
	}
	gotHex, err := os_flash.WriteImageToDevice(context.Background(), bytes.NewReader(payload), dev, int64(len(payload)), nil)
	if err != nil {
		t.Fatalf("WriteImageToDevice: %v", err)
	}
	if gotHex != wantHex {
		t.Fatalf("readback sha256 = %s, want %s", gotHex, wantHex)
	}
}
