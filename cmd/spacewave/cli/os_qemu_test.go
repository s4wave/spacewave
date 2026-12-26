//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/cli"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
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

	// Confirm SHA-256 mismatch fails closed and leaves no corrupt destination file.
	badDir := t.TempDir()
	err = exportVerifiedRunFiles(badDir, []string{"bzImage"}, items, func(osFlashArtifactSummary) io.Reader {
		return bytes.NewReader([]byte("tampered-img-bytes"))
	}, &outBuf)
	if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error, got %v", err)
	}
	if _, serr := os.Stat(filepath.Join(badDir, "bzImage")); !os.IsNotExist(serr) {
		t.Fatalf("corrupt exported file was not removed: %v", serr)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("stream read failed") }

// TestOSQemuExportContainmentAtomicAndStrictVerification covers path traversal,
// symlink escape, atomic staging preserving existing files on failure, empty
// digest refusal, and exact byte count enforcement.
func TestOSQemuExportContainmentAtomicAndStrictVerification(t *testing.T) {
	body := []byte("kernel-image-bytes")
	sum := sha256.Sum256(body)
	hexSum := hex.EncodeToString(sum[:])
	items := []osFlashArtifactSummary{
		{Path: "bzImage", SizeBytes: int64(len(body)), SHA256: hexSum},
		{Path: "nodigest", SizeBytes: int64(len(body)), SHA256: ""},
	}

	// Reject path traversal and absolute paths before touching outDir.
	outDir := t.TempDir()
	var outBuf bytes.Buffer
	for _, bad := range []string{"../bzImage", "/bzImage", "sub/../../bzImage", `sub\bzImage`} {
		err := exportVerifiedRunFiles(outDir, []string{bad}, items, func(osFlashArtifactSummary) io.Reader {
			return bytes.NewReader(body)
		}, &outBuf)
		if err == nil {
			t.Fatalf("expected traversal path %q to be rejected", bad)
		}
	}

	// Reject writing through an existing symlink inside outDir pointing outside outDir.
	outside := filepath.Join(t.TempDir(), "outside.bin")
	if err := os.WriteFile(outside, []byte("keep-outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(outDir, "bzImage")); err != nil {
		t.Fatal(err)
	}
	if err := exportVerifiedRunFiles(outDir, []string{"bzImage"}, items, func(osFlashArtifactSummary) io.Reader {
		return bytes.NewReader(body)
	}, &outBuf); err == nil {
		t.Fatal("expected symlink destination inside outDir to be rejected")
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "keep-outside" {
		t.Fatalf("outside symlink target was modified: %q err=%v", got, err)
	}

	// Existing destination file must remain intact on read error, size mismatch, or SHA-256 mismatch.
	preserveDir := t.TempDir()
	dst := filepath.Join(preserveDir, "bzImage")
	if err := os.WriteFile(dst, []byte("previous-good"), 0o644); err != nil {
		t.Fatal(err)
	}
	failReaders := []struct {
		name    string
		reader  io.Reader
		wantErr string
	}{
		{"read-error", errReader{}, "stream read failed"},
		{"size-mismatch", bytes.NewReader([]byte("short")), "size mismatch"},
		{"sha-mismatch", bytes.NewReader([]byte("tampered-img-bytes")), "SHA-256 mismatch"},
	}
	for _, tc := range failReaders {
		err := exportVerifiedRunFiles(preserveDir, []string{"bzImage"}, items, func(osFlashArtifactSummary) io.Reader {
			return tc.reader
		}, &outBuf)
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Fatalf("%s: expected error containing %q, got %v", tc.name, tc.wantErr, err)
		}
		if got, rerr := os.ReadFile(dst); rerr != nil || string(got) != "previous-good" {
			t.Fatalf("%s: existing file was destroyed: %q err=%v", tc.name, got, rerr)
		}
		entries, rerr := os.ReadDir(preserveDir)
		if rerr != nil || len(entries) != 1 {
			t.Fatalf("%s: leftover temp files in %s: %v", tc.name, preserveDir, entries)
		}
	}

	// Reject empty expected digest fail-closed.
	err := exportVerifiedRunFiles(preserveDir, []string{"nodigest"}, items, func(osFlashArtifactSummary) io.Reader {
		return bytes.NewReader(body)
	}, &outBuf)
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected missing digest error, got %v", err)
	}
}

type mockOSBuildClient struct {
	os_build_service.SRPCOSBuildServiceClient
	verified        bool
	payload         []byte
	shaHex          string
	gotInspectStep  string
	gotReadFileStep string
}

type mockWatchRunStream struct {
	os_build_service.SRPCOSBuildService_WatchBuildRunClient
	snap *os_build_service.BuildRunSnapshot
	sent bool
}

func (s *mockWatchRunStream) Recv() (*os_build_service.BuildRunSnapshot, error) {
	if s.sent {
		return nil, io.EOF
	}
	s.sent = true
	return s.snap, nil
}

func (s *mockWatchRunStream) CloseSend() error { return nil }
func (s *mockWatchRunStream) Close() error     { return nil }

func (m *mockOSBuildClient) WatchBuildRun(_ context.Context, req *os_build_service.WatchBuildRunRequest) (os_build_service.SRPCOSBuildService_WatchBuildRunClient, error) {
	return &mockWatchRunStream{
		snap: &os_build_service.BuildRunSnapshot{
			RunId:        req.GetRunId(),
			ChildSpaceId: req.GetChildSpaceId(),
		},
	}, nil
}

func (m *mockOSBuildClient) InspectArtifactTree(_ context.Context, req *os_build_service.InspectArtifactTreeRequest) (*os_build_service.InspectArtifactTreeResponse, error) {
	m.gotInspectStep = req.GetStepName()
	return &os_build_service.InspectArtifactTreeResponse{
		Verified: m.verified,
		Manifest: &os_build_service.ArtifactTreeManifest{
			Entries: []*os_build_service.ArtifactEntry{
				{Path: "bzImage", Size: int64(len(m.payload)), Sha256: m.shaHex},
			},
		},
	}, nil
}

func (m *mockOSBuildClient) ReadRunFile(_ context.Context, req *os_build_service.ReadRunFileRequest) (*os_build_service.ReadRunFileResponse, error) {
	m.gotReadFileStep = req.GetStepName()
	off := int(req.GetOffset())
	if off >= len(m.payload) {
		return &os_build_service.ReadRunFileResponse{Eof: true}, nil
	}
	return &os_build_service.ReadRunFileResponse{
		Data: m.payload[off:],
		Eof:  true,
	}, nil
}

// TestOSQemuExportPropagatesStepAndRequiresVerifiedTree verifies that remote
// export refuses Verified=false responses and forwards --step to both RPCs.
func TestOSQemuExportPropagatesStepAndRequiresVerifiedTree(t *testing.T) {
	body := []byte("remote-step-kernel")
	sum := sha256.Sum256(body)
	hexSum := hex.EncodeToString(sum[:])

	// Unverified remote artifact tree must be rejected before reading any file.
	unverifiedClient := &mockOSBuildClient{verified: false, payload: body, shaHex: hexSum}
	host := &osHostConnection{build: unverifiedClient}
	var outBuf bytes.Buffer
	err := exportRunArtifactsFromHost(t.Context(), host, "run-1", "child-1", "custom-step", "images", t.TempDir(), []string{"bzImage"}, &outBuf)
	if err == nil || !strings.Contains(err.Error(), "not verified") {
		t.Fatalf("expected unverified artifact tree rejection, got %v", err)
	}
	if unverifiedClient.gotInspectStep != "custom-step" {
		t.Fatalf("InspectArtifactTree StepName = %q, want custom-step", unverifiedClient.gotInspectStep)
	}

	// Verified remote artifact tree propagates --step to both InspectArtifactTree and ReadRunFile.
	verifiedClient := &mockOSBuildClient{verified: true, payload: body, shaHex: hexSum}
	host = &osHostConnection{build: verifiedClient}
	outDir := t.TempDir()
	if err := exportRunArtifactsFromHost(t.Context(), host, "run-1", "child-1", "custom-step", "images", outDir, []string{"bzImage"}, &outBuf); err != nil {
		t.Fatalf("exportRunArtifactsFromHost: %v", err)
	}
	if verifiedClient.gotInspectStep != "custom-step" || verifiedClient.gotReadFileStep != "custom-step" {
		t.Fatalf("step mismatch: inspect=%q read=%q, want custom-step", verifiedClient.gotInspectStep, verifiedClient.gotReadFileStep)
	}
	if got, rerr := os.ReadFile(filepath.Join(outDir, "bzImage")); rerr != nil || !bytes.Equal(got, body) {
		t.Fatalf("exported remote file = %q, err=%v", got, rerr)
	}
}
