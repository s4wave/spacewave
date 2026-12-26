//go:build !js

package spacewave_cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/cli"
)

// TestOSQemuSubcommandsAndSHA256Sums verifies spacewave os qemu command wiring
// and SHA256SUMS parsing.
func TestOSQemuSubcommandsAndSHA256Sums(t *testing.T) {
	// Confirm spacewave os includes the qemu subcommand with expected actions.
	osCmd := newOSCommand(nil)
	var qemuCmdFound bool
	wantSubs := map[string]bool{
		"export":  false,
		"start":   false,
		"console": false,
		"status":  false,
		"stop":    false,
	}
	for _, sub := range osCmd.Subcommands {
		if sub.Name != "qemu" {
			continue
		}
		qemuCmdFound = true
		for _, qsub := range sub.Subcommands {
			if _, ok := wantSubs[qsub.Name]; ok {
				wantSubs[qsub.Name] = true
			}
		}
	}
	if !qemuCmdFound {
		t.Fatal("spacewave os missing qemu subcommand")
	}
	for name, seen := range wantSubs {
		if !seen {
			t.Fatalf("spacewave os qemu missing subcommand %q", name)
		}
	}

	// Verify SHA256SUMS parsing handles binary-mode stars and ./ prefixes.
	got := map[string]string{}
	parseSHA256Sums([]byte("AABBCC  ./bzImage\nddeeff *rootfs.cpio.lz4\n"), got)
	if got["bzImage"] != "aabbcc" {
		t.Fatalf("bzImage digest = %q, want aabbcc", got["bzImage"])
	}
	if got["rootfs.cpio.lz4"] != "ddeeff" {
		t.Fatalf("rootfs.cpio.lz4 digest = %q, want ddeeff", got["rootfs.cpio.lz4"])
	}
}

// TestOSQemuExportSupportsDeviceAndVerifiesSHA256 checks that spacewave os qemu
// export exposes --device with an optional --child-space flag and that remote
// export streams verified files while rejecting digest mismatches fail-closed.
func TestOSQemuExportSupportsDeviceAndVerifiesSHA256(t *testing.T) {
	// Locate the export subcommand and verify --device and optional --child-space flags.
	osCmd := newOSCommand(nil)
	var exportCmd *cli.Command
	for _, sub := range osCmd.Subcommands {
		if sub.Name != "qemu" {
			continue
		}
		for _, qsub := range sub.Subcommands {
			if qsub.Name == "export" {
				exportCmd = qsub
			}
		}
	}
	if exportCmd == nil {
		t.Fatal("spacewave os qemu missing export subcommand")
	}
	var sawDevice, sawChildSpace bool
	for _, f := range exportCmd.Flags {
		sf, ok := f.(*cli.StringFlag)
		if !ok {
			continue
		}
		switch sf.Name {
		case "device":
			sawDevice = true
		case "child-space":
			sawChildSpace = true
			if sf.Required {
				t.Fatal("os qemu export --child-space must be optional when --device is set")
			}
		}
	}
	if !sawDevice || !sawChildSpace {
		t.Fatalf("os qemu export flags missing device (%v) or child-space (%v)", sawDevice, sawChildSpace)
	}

	// Stream two valid verified artifacts and confirm bytes, digests, and output lines.
	bodyA := []byte("kernel-image-bytes")
	sumA := sha256.Sum256(bodyA)
	hexA := hex.EncodeToString(sumA[:])
	bodyB := []byte("rootfs-archive-bytes")
	sumB := sha256.Sum256(bodyB)
	hexB := hex.EncodeToString(sumB[:])
	items := []osFlashArtifactSummary{
		{Path: "bzImage", SizeBytes: int64(len(bodyA)), SHA256: hexA},
		{Path: "rootfs.cpio.lz4", SizeBytes: int64(len(bodyB)), SHA256: hexB},
	}
	payloads := map[string][]byte{"bzImage": bodyA, "rootfs.cpio.lz4": bodyB}
	outDir := t.TempDir()
	var outBuf bytes.Buffer
	err := exportVerifiedRunFiles(outDir, []string{"bzImage", "./rootfs.cpio.lz4"}, items, func(item osFlashArtifactSummary) io.Reader {
		return bytes.NewReader(payloads[item.Path])
	}, &outBuf)
	if err != nil {
		t.Fatalf("exportVerifiedRunFiles: %v", err)
	}
	if got, rerr := os.ReadFile(filepath.Join(outDir, "bzImage")); rerr != nil || !bytes.Equal(got, bodyA) {
		t.Fatalf("exported bzImage = %q, err=%v", got, rerr)
	}
	if !strings.Contains(outBuf.String(), "exported bzImage (18 bytes, sha256="+hexA+")") {
		t.Fatalf("unexpected stdout: %q", outBuf.String())
	}

	// Confirm SHA-256 mismatch fails closed and deletes the corrupt destination file.
	badDir := t.TempDir()
	err = exportVerifiedRunFiles(badDir, []string{"bzImage"}, items, func(osFlashArtifactSummary) io.Reader {
		return bytes.NewReader([]byte("tampered"))
	}, &outBuf)
	if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error, got %v", err)
	}
	if _, serr := os.Stat(filepath.Join(badDir, "bzImage")); !os.IsNotExist(serr) {
		t.Fatalf("corrupt exported file was not removed: %v", serr)
	}
}
