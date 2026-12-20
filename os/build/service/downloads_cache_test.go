package os_build_service_test

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// mapDownloadFetcher serves deterministic in-memory archives and counts fetches.
type mapDownloadFetcher struct {
	data  map[string][]byte
	calls atomic.Int32
}

// FetchArchive returns the mapped bytes for req.GetFilename() and increments calls.
func (f *mapDownloadFetcher) FetchArchive(_ context.Context, req *os_build_service.DownloadRequirement) ([]byte, error) {
	f.calls.Add(1)
	raw, ok := f.data[req.GetFilename()]
	if !ok {
		return nil, os_build_service.ErrDownloadFetchFailed
	}
	return raw, nil
}

// sha256Hex returns the lowercase 64-hex SHA-256 digest of b.
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// TestDownloadsCacheVerifyReuseConcurrentAndFreeze proves trusted hash
// verification, corrupt archive rejection, repeat offline reuse with zero
// fetches, safe concurrent merges, and immutable per-plan root freezing.
func TestDownloadsCacheVerifyReuseConcurrentAndFreeze(t *testing.T) {
	// Verify Buildroot .hash file parsing handles sha256 and sha512 while ignoring comments.
	sha512Sum := sha512.Sum512([]byte("binutils-2.47"))
	sha512Hex := hex.EncodeToString(sha512Sum[:])
	parsed := os_build_service.ParseBuildrootHashContent([]byte(`
# Upstream hashes
md5  0123456789abcdef0123456789abcdef  ignored.tar.gz
sha256  ` + sha256Hex([]byte("busybox-v1")) + `  busybox-1.36.1.tar.bz2
sha512  ` + sha512Hex + `  binutils-2.47.tar.xz
`))
	if got := parsed["busybox-1.36.1.tar.bz2"]; got != sha256Hex([]byte("busybox-v1")) {
		t.Fatalf("ParseBuildrootHashContent sha256 got %q, want %q", got, sha256Hex([]byte("busybox-v1")))
	}
	if got := parsed["binutils-2.47.tar.xz"]; got != sha512Hex {
		t.Fatalf("ParseBuildrootHashContent sha512 got %q, want %q", got, sha512Hex)
	}

	// Verify EffectiveDownloadsMode defaults new workspaces to SHARED_CACHE and
	// preserves existing fixed pins without migration.
	if mode := os_build_service.EffectiveDownloadsMode(&os_workspace.SkiffOSWorkspace{}); mode != os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE {
		t.Fatalf("default mode=%s, want SHARED_CACHE", mode)
	}
	if mode := os_build_service.EffectiveDownloadsMode(&os_workspace.SkiffOSWorkspace{
		DownloadsSourceKey: "os/dl/legacy",
		DownloadsRevision:  "deadbeef",
	}); mode != os_workspace.DownloadsMode_DOWNLOADS_MODE_FIXED_SNAPSHOT {
		t.Fatalf("legacy fixed pin mode=%s, want FIXED_SNAPSHOT", mode)
	}

	// Boot a real Spacewave parent Space testbed.
	h := newServiceHarness(t, nil, nil, false)
	archiveA := []byte("verified-busybox-archive-bytes")
	archiveB := []byte("verified-jq-archive-bytes")
	archiveC := []byte("verified-zlib-archive-bytes")
	fetcher := &mapDownloadFetcher{
		data: map[string][]byte{
			"busybox.tar.bz2": archiveA,
			"jq.tar.gz":       archiveB,
			"zlib.tar.xz":     archiveC,
			"corrupt.tar.gz":  []byte("tampered-bytes"),
		},
	}

	// Missing trusted hash must fail closed with ErrUnverifiedDownload.
	_, err := os_build_service.EnsureDownloadsInCache(
		h.ctx, h.parentEngine, h.parentWS, "os/workspace/test", "",
		[]*os_build_service.DownloadRequirement{{
			PackageName: "busybox",
			Filename:    "busybox.tar.bz2",
			Uris:        []string{"https://example.invalid/busybox.tar.bz2"},
		}},
		fetcher, time.Now(),
	)
	if !errors.Is(err, os_build_service.ErrUnverifiedDownload) {
		t.Fatalf("missing hash error=%v, want ErrUnverifiedDownload", err)
	}

	// Corrupt archive must be rejected before entering UnixFS.
	_, err = os_build_service.EnsureDownloadsInCache(
		h.ctx, h.parentEngine, h.parentWS, "os/workspace/test", "",
		[]*os_build_service.DownloadRequirement{{
			PackageName: "corrupt",
			Filename:    "corrupt.tar.gz",
			Uris:        []string{"https://example.invalid/corrupt.tar.gz"},
			Sha256:      sha256Hex([]byte("expected-original-bytes")),
		}},
		fetcher, time.Now(),
	)
	if !errors.Is(err, os_build_service.ErrCorruptDownload) {
		t.Fatalf("corrupt archive error=%v, want ErrCorruptDownload", err)
	}

	// First plan fetches and merges archiveA into the Space's growing cache.
	fetcher.calls.Store(0)
	res1, err := os_build_service.EnsureDownloadsInCache(
		h.ctx, h.parentEngine, h.parentWS, "os/workspace/test", "",
		[]*os_build_service.DownloadRequirement{{
			PackageName: "busybox",
			Filename:    "busybox.tar.bz2",
			Uris:        []string{"https://example.invalid/busybox.tar.bz2"},
			Sha256:      sha256Hex(archiveA),
		}},
		fetcher, time.Now(),
	)
	if err != nil {
		t.Fatalf("EnsureDownloadsInCache #1: %v", err)
	}
	if res1.AddedCount != 1 || fetcher.calls.Load() != 1 {
		t.Fatalf("res1 added=%d calls=%d, want 1/1", res1.AddedCount, fetcher.calls.Load())
	}
	frozenPlan1 := res1.FrozenRef

	// Repeat offline build reuses archiveA with ZERO network fetches.
	fetcher.calls.Store(0)
	resRepeat, err := os_build_service.EnsureDownloadsInCache(
		h.ctx, h.parentEngine, h.parentWS, "os/workspace/test", res1.CacheKey,
		[]*os_build_service.DownloadRequirement{{
			PackageName: "busybox",
			Filename:    "busybox.tar.bz2",
			Uris:        []string{"https://example.invalid/busybox.tar.bz2"},
			Sha256:      sha256Hex(archiveA),
		}},
		fetcher, time.Now(),
	)
	if err != nil {
		t.Fatalf("EnsureDownloadsInCache repeat: %v", err)
	}
	if resRepeat.ReusedCount != 1 || resRepeat.AddedCount != 0 || fetcher.calls.Load() != 0 {
		t.Fatalf("repeat reused=%d added=%d calls=%d, want 1/0/0", resRepeat.ReusedCount, resRepeat.AddedCount, fetcher.calls.Load())
	}

	// Concurrent additions of archiveB and archiveC must both survive in the growing cache.
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, gerr := os_build_service.EnsureDownloadsInCache(
			h.ctx, h.parentEngine, h.parentWS, "os/workspace/test", res1.CacheKey,
			[]*os_build_service.DownloadRequirement{{
				PackageName: "jq",
				Filename:    "jq.tar.gz",
				Uris:        []string{"https://example.invalid/jq.tar.gz"},
				Sha256:      sha256Hex(archiveB),
			}},
			fetcher, time.Now(),
		)
		errCh <- gerr
	}()
	go func() {
		defer wg.Done()
		_, gerr := os_build_service.EnsureDownloadsInCache(
			h.ctx, h.parentEngine, h.parentWS, "os/workspace/test", res1.CacheKey,
			[]*os_build_service.DownloadRequirement{{
				PackageName: "zlib",
				Filename:    "zlib.tar.xz",
				Uris:        []string{"https://example.invalid/zlib.tar.xz"},
				Sha256:      sha256Hex(archiveC),
			}},
			fetcher, time.Now(),
		)
		errCh <- gerr
	}()
	wg.Wait()
	close(errCh)
	for gerr := range errCh {
		if gerr != nil {
			t.Fatalf("concurrent cache update failed: %v", gerr)
		}
	}

	// Confirm all three archives exist in the latest growing cache with ZERO fetches.
	fetcher.calls.Store(0)
	resAll, err := os_build_service.EnsureDownloadsInCache(
		h.ctx, h.parentEngine, h.parentWS, "os/workspace/test", res1.CacheKey,
		[]*os_build_service.DownloadRequirement{
			{PackageName: "busybox", Filename: "busybox.tar.bz2", Sha256: sha256Hex(archiveA)},
			{PackageName: "jq", Filename: "jq.tar.gz", Sha256: sha256Hex(archiveB)},
			{PackageName: "zlib", Filename: "zlib.tar.xz", Sha256: sha256Hex(archiveC)},
		},
		fetcher, time.Now(),
	)
	if err != nil {
		t.Fatalf("EnsureDownloadsInCache verify all: %v", err)
	}
	if resAll.ReusedCount != 3 || fetcher.calls.Load() != 0 {
		t.Fatalf("verify all reused=%d calls=%d, want 3/0", resAll.ReusedCount, fetcher.calls.Load())
	}

	// Confirm the older frozen plan root still sees ONLY its original snapshot (1 entry).
	oldManifest, err := os_build.InspectUnixFSTree(h.ctx, h.parentWS, "dl-plan1", frozenPlan1)
	if err != nil {
		t.Fatalf("InspectUnixFSTree frozenPlan1: %v", err)
	}
	if len(oldManifest.Entries) != 1 || oldManifest.Entries[0].Path != "busybox/busybox.tar.bz2" {
		t.Fatalf("older frozen plan snapshot mutated: entries=%+v", oldManifest.Entries)
	}
}

func TestNormalizeBuildrootDownloadURI(t *testing.T) {
	t.Parallel()

	// Verify Buildroot mirror URIs, direct URLs, and rejected non-HTTP schemes.
	cases := []struct {
		raw      string
		filename string
		want     string
	}{
		{
			raw:      "https://example.invalid/busybox-1.36.1.tar.bz2",
			filename: "busybox-1.36.1.tar.bz2",
			want:     "https://example.invalid/busybox-1.36.1.tar.bz2",
		},
		{
			raw:      "https+https://github.com/tukaani-project/xz/releases/download/v5.8.4",
			filename: "xz-5.8.4.tar.bz2",
			want:     "https://github.com/tukaani-project/xz/releases/download/v5.8.4/xz-5.8.4.tar.bz2",
		},
		{
			raw:      "https|urlencode+https://sources.buildroot.net/xz/",
			filename: "xz+5.8.4.tar.bz2",
			want:     "https://sources.buildroot.net/xz/xz+5.8.4.tar.bz2",
		},
		{
			raw:      "git+https://example.invalid/repo.git",
			filename: "repo.tar.gz",
			want:     "",
		},
		{
			raw:      "file:///etc/passwd",
			filename: "passwd",
			want:     "",
		},
	}
	for _, tc := range cases {
		if got := os_build_service.NormalizeBuildrootDownloadURI(tc.raw, tc.filename); got != tc.want {
			t.Errorf("NormalizeBuildrootDownloadURI(%q, %q) = %q, want %q", tc.raw, tc.filename, got, tc.want)
		}
	}
}
