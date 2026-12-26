//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	os_build_service "github.com/s4wave/spacewave/os/build/service"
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

func TestOSConfigDiffFiltersUnchangedAndFormatsLabels(t *testing.T) {
	t.Parallel()

	// Build a resolution with one changed symbol, one blocked symbol, and one unchanged override.
	resolved := &os_workspace.SolveResolved{
		CanSave: true,
		Buildroot: &os_kconfig.DomainResolution{
			Domain:                os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
			RoundtripVerified:     true,
			EffectiveConfigDigest: "abc123",
			ChangedSymbols: []*os_kconfig.SymbolEntry{
				{Name: "BR2_PACKAGE_JQ", BaselineValue: "n", EffectiveValue: "y", RequestedValue: "y"},
				{Name: "BR2_ARCH", BaselineValue: "x86_64", EffectiveValue: "x86_64", RequestedValue: "x86_64"},
				{Name: "BR2_BLOCKED_SYM", BaselineValue: "n", EffectiveValue: "n", RequestedValue: "y", Blocked: true},
			},
		},
	}

	// Render diff output and verify unchanged override noise is omitted.
	var buf bytes.Buffer
	if err := renderOSConfigDiffText(&buf, "os/workspace/demo", 1, 0, false, nil, resolved); err != nil {
		t.Fatalf("renderOSConfigDiffText: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Buildroot (roundtrip_verified=true") || strings.Contains(out, "KCONFIG_DOMAIN_BUILDROOT") {
		t.Fatalf("expected human domain heading in diff output, got:\n%s", out)
	}
	if !strings.Contains(out, "BR2_PACKAGE_JQ") || !strings.Contains(out, "BR2_BLOCKED_SYM") {
		t.Fatalf("expected changed and blocked symbols in diff output, got:\n%s", out)
	}
	if strings.Contains(out, "BR2_ARCH") || !strings.Contains(out, "1 unchanged override entries omitted") {
		t.Fatalf("expected unchanged override omitted with count, got:\n%s", out)
	}

	// Verify workspace config text formats source and downloads mode enums cleanly.
	var showBuf bytes.Buffer
	err := renderOSWorkspaceConfigText(&showBuf, "os/workspace/demo", &os_workspace.SkiffOSWorkspace{
		Name:               "Demo",
		Board:              "intel/x64",
		DownloadsSourceKey: "os/sources/pin",
	})
	if err != nil {
		t.Fatalf("renderOSWorkspaceConfigText: %v", err)
	}
	showOut := showBuf.String()
	if strings.Contains(showOut, "SYSTEM_SOURCE_MODE_") || strings.Contains(showOut, "DOWNLOADS_MODE_") {
		t.Fatalf("expected human mode labels, got:\n%s", showOut)
	}
	if !strings.Contains(showOut, "SkiffOS (default)") || !strings.Contains(showOut, "Fixed offline snapshot") {
		t.Fatalf("missing expected human labels in:\n%s", showOut)
	}
}

// TestRunFileChunkReaderPipelinedOrderingAndCompat verifies that pipelined
// 1 MiB streaming reassembles chunks in exact order despite out-of-order RPC
// latency, adapts cleanly to older 256 KiB servers, and cancels cleanly on Close.
func TestRunFileChunkReaderPipelinedOrderingAndCompat(t *testing.T) {
	// Build a deterministic 3.5 MiB payload and compute its expected SHA-256.
	payload := make([]byte, 3*1024*1024+512*1024)
	for i := range payload {
		payload[i] = byte((i*31 + 17) & 0xff)
	}
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	// Stream with out-of-order delays and verify exact digest and concurrency > 1.
	var inFlight, maxInFlight atomic.Int32
	reader := &runFileChunkReader{
		ctx:       t.Context(),
		runID:     "run-pipe",
		filePath:  "disk.img",
		totalSize: int64(len(payload)),
		fetchFn: func(ctx context.Context, req *os_build_service.ReadRunFileRequest) (*os_build_service.ReadRunFileResponse, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			// Make earlier chunks slightly slower than later chunks to force out-of-order arrival.
			delay := time.Duration(4-(req.GetOffset()/(1<<20))%4) * 2 * time.Millisecond
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			start := int(req.GetOffset())
			end := min(start+int(req.GetMaxBytes()), len(payload))
			return &os_build_service.ReadRunFileResponse{Data: payload[start:end]}, nil
		},
	}
	defer func() { _ = reader.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, reader)
	if err != nil || n != int64(len(payload)) {
		t.Fatalf("pipelined copy n=%d err=%v, want %d", n, err, len(payload))
	}
	if gotHex := hex.EncodeToString(h.Sum(nil)); gotHex != wantHex {
		t.Fatalf("pipelined SHA-256=%s, want %s", gotHex, wantHex)
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected pipelined concurrency >= 2, got %d", maxInFlight.Load())
	}

	// Verify backward compatibility with an older server that caps responses at 256 KiB.
	compatReader := &runFileChunkReader{
		ctx:       t.Context(),
		runID:     "run-compat",
		filePath:  "disk.img",
		totalSize: int64(len(payload)),
		fetchFn: func(_ context.Context, req *os_build_service.ReadRunFileRequest) (*os_build_service.ReadRunFileResponse, error) {
			start := int(req.GetOffset())
			limit := min(int(req.GetMaxBytes()), 256<<10)
			end := min(start+limit, len(payload))
			return &os_build_service.ReadRunFileResponse{Data: payload[start:end]}, nil
		},
	}
	defer func() { _ = compatReader.Close() }()
	h2 := sha256.New()
	n2, err := io.Copy(h2, compatReader)
	if err != nil || n2 != int64(len(payload)) {
		t.Fatalf("compat copy n=%d err=%v, want %d", n2, err, len(payload))
	}
	if gotHex := hex.EncodeToString(h2.Sum(nil)); gotHex != wantHex {
		t.Fatalf("compat SHA-256=%s, want %s", gotHex, wantHex)
	}
}

// BenchmarkRunFileChunkReaderThroughput compares sequential 256 KiB reads
// against 4-way pipelined 1 MiB reads over a simulated 10 ms Device RPC link.
func BenchmarkRunFileChunkReaderThroughput(b *testing.B) {
	// Prepare a 4 MiB payload served with a fixed 10 ms per-RPC RTT.
	const size = 4 << 20
	payload := make([]byte, size)
	fetch := func(ctx context.Context, req *os_build_service.ReadRunFileRequest) (*os_build_service.ReadRunFileResponse, error) {
		select {
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		start := int(req.GetOffset())
		end := min(start+int(req.GetMaxBytes()), len(payload))
		return &os_build_service.ReadRunFileResponse{Data: payload[start:end]}, nil
	}

	// Run both before (256 KiB sequential) and after (1 MiB 4-way pipelined) sub-benchmarks.
	for _, tc := range []struct {
		name      string
		chunkSize uint32
		window    int
	}{
		{name: "Before_Sequential256KiB", chunkSize: 256 << 10, window: 1},
		{name: "After_Pipelined1MiB", chunkSize: 1 << 20, window: 4},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(size)
			b.ResetTimer()
			for range b.N {
				r := &runFileChunkReader{
					ctx:            b.Context(),
					runID:          "run-bench",
					filePath:       "disk.img",
					totalSize:      size,
					chunkSize:      tc.chunkSize,
					prefetchWindow: tc.window,
					fetchFn:        fetch,
				}
				if _, err := io.Copy(io.Discard, r); err != nil {
					b.Fatal(err)
				}
				_ = r.Close()
			}
		})
	}
}

// TestRunFileChunkReaderMidStreamShortResponse verifies that a short response
// after the initial full-size probe restarts speculative prefetch at the actual
// consumed offset without skipping bytes or corrupting the stream.
func TestRunFileChunkReaderMidStreamShortResponse(t *testing.T) {
	// Build a deterministic 20 KiB payload across five 4 KiB chunks.
	const chunkSize = 4 << 10
	payload := make([]byte, 5*chunkSize)
	for i := range payload {
		payload[i] = byte((i*31 + 7) & 0xff)
	}
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	// Serve chunk 0 at full size (confirming probe), then return a short 1.5 KiB
	// response once when chunk 1 (offset 4 KiB) is first requested while pipelined
	// speculative RPCs for chunks 2..4 are already in flight.
	var mu sync.Mutex
	shortenedOnce := false
	fetch := func(ctx context.Context, req *os_build_service.ReadRunFileRequest) (*os_build_service.ReadRunFileResponse, error) {
		start := int(req.GetOffset())
		end := min(start+int(req.GetMaxBytes()), len(payload))
		mu.Lock()
		if start == chunkSize && !shortenedOnce {
			shortenedOnce = true
			end = min(start+1536, len(payload))
		}
		mu.Unlock()
		return &os_build_service.ReadRunFileResponse{Data: payload[start:end]}, nil
	}

	r := &runFileChunkReader{
		ctx:            t.Context(),
		runID:          "run-mid-short",
		filePath:       "disk.img",
		totalSize:      int64(len(payload)),
		chunkSize:      chunkSize,
		prefetchWindow: 4,
		fetchFn:        fetch,
	}
	defer func() { _ = r.Close() }()

	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll after mid-stream short chunk: %v", err)
	}
	if len(got) != len(payload) {
		t.Fatalf("read len=%d, want %d", len(got), len(payload))
	}
	gotSum := sha256.Sum256(got)
	if gotHex := hex.EncodeToString(gotSum[:]); gotHex != wantHex {
		t.Fatalf("SHA-256=%s, want %s", gotHex, wantHex)
	}
}
