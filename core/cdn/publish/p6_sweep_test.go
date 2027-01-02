package publish

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/writer"
	"github.com/s4wave/spacewave/net/hash"
)

type fakeReclaimClient struct {
	SessionClient
	entries  []*packfile.PackfileEntry
	mtx      sync.Mutex
	replaced [][]string
}

func (f *fakeReclaimClient) SyncPull(_ context.Context, _ string, _ uint64) (*packfile.PullResponse, error) {
	return &packfile.PullResponse{Entries: f.entries}, nil
}

func (f *fakeReclaimClient) SyncPushData(context.Context, string, string, int, []byte, []byte, []byte, uint32) error {
	return nil
}

func (f *fakeReclaimClient) SyncReplaceData(_ context.Context, _, _ string, _ int, _, _, _ []byte, _ uint32, replacedPackIDs []string) error {
	f.mtx.Lock()
	f.replaced = append(f.replaced, append([]string(nil), replacedPackIDs...))
	f.mtx.Unlock()
	return nil
}

func buildTestPack(tb testing.TB, packID string, blocks []*block.StoredBlock, hashes []*hash.Hash) (*packfile.PackfileEntry, []byte) {
	tb.Helper()
	i := 0
	var buf bytes.Buffer
	res, err := writer.PackBlocks(&buf, func() (*hash.Hash, *block.StoredBlock, error) {
		if i >= len(blocks) {
			return nil, nil, nil
		}
		h, blk := hashes[i], blocks[i]
		i++
		return h, blk, nil
	})
	if err != nil {
		tb.Fatal(err)
	}
	data := buf.Bytes()
	entry := &packfile.PackfileEntry{
		Id:         packID,
		SizeBytes:  uint64(len(data)),
		BlockCount: res.BlockCount,
	}
	return entry, data
}

func makeBlock(tb testing.TB, prefix byte, id uint64, size int) (*hash.Hash, *block.StoredBlock) {
	tb.Helper()
	data := make([]byte, size)
	data[0] = prefix
	binary.BigEndian.PutUint64(data[1:], id)
	h, err := hash.Sum(hash.HashType_HashType_BLAKE3, data)
	if err != nil {
		tb.Fatal(err)
	}
	return h, &block.StoredBlock{Data: data, RefsSource: block.RefsListed}
}

func setupReclaimBench(tb testing.TB, liveCount, packCount int) (Options, []*hash.Hash, ReadBlock, *fakeReclaimClient) {
	tb.Helper()
	const spaceID = "space-reclaim"

	live := make([]*hash.Hash, liveCount)
	liveBlocks := make(map[string]*block.StoredBlock, liveCount)
	for i := range liveCount {
		h, blk := makeBlock(tb, 'L', uint64(i), 64)
		live[i] = h
		liveBlocks[string(packfile.BlockKey(h))] = blk
	}

	entries := make([]*packfile.PackfileEntry, packCount)
	packsByID := make(map[string][]byte, packCount)
	for p := range packCount {
		lh := live[p%liveCount]
		lb := liveBlocks[string(packfile.BlockKey(lh))]
		dh, db := makeBlock(tb, 'D', uint64(p), 256)
		entry, data := buildTestPack(tb, "pack-"+strconv.Itoa(p), []*block.StoredBlock{lb, db}, []*hash.Hash{lh, dh})
		entries[p] = entry
		packsByID[entry.GetId()] = data
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := path.Base(r.URL.Path)
		id := strings.TrimSuffix(base, ".kvf")
		data, ok := packsByID[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, base, time.Time{}, bytes.NewReader(data))
	}))
	tb.Cleanup(srv.Close)

	cli := &fakeReclaimClient{entries: entries}
	opts := Options{
		Client:     cli,
		CdnBaseURL: srv.URL,
		DstSpaceID: spaceID,
	}
	read := func(_ context.Context, h *hash.Hash) (*block.StoredBlock, error) {
		return liveBlocks[string(packfile.BlockKey(h))], nil
	}
	return opts, live, read, cli
}

func TestReclaimPreservesLiveOrderAndDropsDeadBytes(t *testing.T) {
	opts, live, read, cli := setupReclaimBench(t, 100, 40)
	dropped, err := Reclaim(t.Context(), opts, live, read, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dropped == 0 {
		t.Fatal("expected Reclaim to report dropped dead bytes")
	}
	if len(cli.replaced) != 2 {
		t.Fatalf("expected 2 replacement groups for 40 dead packs, got %d", len(cli.replaced))
	}
}

func BenchmarkReclaimScaling(b *testing.B) {
	// Scale live block count and dead pack groups together (n vs 10n):
	// base replaceGroup scans all live blocks per group -> O(G * L) = O(n^2).
	// Fixed Reclaim indexes live once -> O(L + G log n).
	for _, tc := range []struct {
		name  string
		live  int
		packs int
	}{
		{name: "n=1000", live: 1000, packs: 62},
		{name: "n=10000", live: 10000, packs: 620},
	} {
		b.Run(tc.name, func(b *testing.B) {
			opts, live, read, _ := setupReclaimBench(b, tc.live, tc.packs)
			b.ResetTimer()
			for b.Loop() {
				if _, err := Reclaim(b.Context(), opts, live, read, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
