package packcopy

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy/measurecache"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/sirupsen/logrus"
)

// testBlock is one block of the test graph.
type testBlock struct {
	// ref is the block's ref.
	ref *block.BlockRef
	// data is the block's bytes.
	data []byte
	// refs are the block's children.
	refs []*block.BlockRef
}

// newTestBlock builds a block over its children.
func newTestBlock(t *testing.T, name string, children ...*testBlock) *testBlock {
	t.Helper()
	data := []byte(name)
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &testBlock{ref: ref, data: data}
	for _, child := range children {
		b.refs = append(b.refs, child.ref)
	}
	return b
}

// smallPacks gives a target two-block packs, so a small graph spans several.
type smallPacks struct {
	*block_store_s3.PackStore
}

// GetBatchLimits returns two-block packs.
func (s smallPacks) GetBatchLimits() block.BatchLimits {
	limits := s.PackStore.GetBatchLimits()
	limits.Blocks = 2
	return limits
}

// corruptSource serves wrong bytes for one block.
type corruptSource struct {
	Source
	// bad is the block served wrong.
	bad *block.BlockRef
}

// GetStoredBlock fails the bad block's read as corrupt, as a store that
// verifies its reads does.
func (c corruptSource) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	stored, err := c.Source.GetStoredBlock(ctx, ref)
	if stored != nil && ref.EqualsRef(c.bad) {
		return nil, &block.CorruptError{Ref: ref}
	}
	return stored, err
}

// holeList collects a copy's holes.
type holeList struct {
	// mtx guards reasons.
	mtx sync.Mutex
	// reasons holds each hole's reason by ref.
	reasons map[string]string
}

// add records a hole.
func (h *holeList) add(ref *block.BlockRef, reason string) error {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	h.reasons[ref.MarshalString()] = reason
	return nil
}

// provenRefs lists which of the blocks have a proof.
func provenRefs(t *testing.T, ctx context.Context, proofs kvtx.Store, blocks []*testBlock) []*testBlock {
	t.Helper()
	tx, err := proofs.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	var out []*testBlock
	for _, b := range blocks {
		_, found, err := tx.Get(ctx, packfile.BlockKey(b.ref.GetHash()))
		if err != nil {
			t.Fatal(err)
		}
		if found {
			out = append(out, b)
		}
	}
	return out
}

// checkProofs fails when a proven block or anything under it is not durable
// with its true refs, as read by a store that shares nothing with the copy.
func checkProofs(t *testing.T, ctx context.Context, client *block_store_s3.Client, proofs kvtx.Store, blocks []*testBlock) {
	t.Helper()
	reader := block_store_s3.NewPackStore(logrus.NewEntry(logrus.New()), client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true})
	defer reader.Close()
	byRef := make(map[string]*testBlock)
	for _, b := range blocks {
		byRef[b.ref.MarshalString()] = b
	}
	var check func(b *testBlock)
	check = func(b *testBlock) {
		stored, err := reader.GetStoredBlock(ctx, b.ref)
		if err != nil {
			t.Fatal(err)
		}
		if stored == nil || !bytes.Equal(stored.Data, b.data) || len(stored.Refs) != len(b.refs) {
			t.Fatalf("proof runs ahead of block %q: %v", b.data, stored)
		}
		for _, ref := range b.refs {
			check(byRef[ref.MarshalString()])
		}
	}
	for _, b := range provenRefs(t, ctx, proofs, blocks) {
		check(b)
	}
}

// writeFrames writes blocks as a frame file, ending in a cut frame.
func writeFrames(t *testing.T, path string, blocks ...*testBlock) {
	t.Helper()
	var out []byte
	for _, b := range blocks {
		key := packfile.BlockKey(b.ref.GetHash())
		obj, err := block.EncodeBlockObject(b.data, b.refs, true)
		if err != nil {
			t.Fatal(err)
		}
		out = binary.AppendUvarint(out, uint64(len(key)))
		out = append(out, key...)
		out = binary.AppendUvarint(out, 1)
		out = binary.AppendUvarint(out, uint64(len(obj)))
		out = append(out, obj...)
	}
	out = append(out, 40, 1, 2)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestCopyRunThrough walks one store through the life of a copy: a corrupted
// read, a missing block, a block listed with unknown refs, a failed pack among
// concurrent uploads, a resume, a spent budget and a pull that fills the holes.
func TestCopyRunThrough(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Build the graph. shared has two parents, and the root reaches it twice.
	leaf := newTestBlock(t, "leaf")
	missing := newTestBlock(t, "missing")
	unknown := newTestBlock(t, "unknown", leaf)
	bad := newTestBlock(t, "bad")
	shared := newTestBlock(t, "shared", missing)
	left := newTestBlock(t, "left", shared, bad)
	right := newTestBlock(t, "right", shared, unknown)
	other := newTestBlock(t, "other")
	filler := newTestBlock(t, "filler", other)
	root := newTestBlock(t, "root", left, right, filler)
	blocks := []*testBlock{root, left, right, filler, other, shared, unknown, leaf, bad, missing}

	// Fill the source without the missing block. The unknown block's pack
	// entry claims it is a leaf, as the bad old records do.
	bucket, client := s3test.New(t)
	source := block_store_s3.NewPackStore(le, client, s3test.BucketName, "src/", &block_store_s3.PackStoreOptions{KeepPacks: true})
	defer source.Close()
	var batch []*block.PutBatchEntry
	for _, b := range blocks {
		switch b {
		case missing:
		case unknown:
			batch = append(batch, &block.PutBatchEntry{Ref: b.ref, Data: b.data, RefsKnown: true})
		default:
			batch = append(batch, &block.PutBatchEntry{Ref: b.ref, Data: b.data, Refs: b.refs, RefsKnown: true})
		}
	}
	if _, err := source.PutBlockBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}
	list := hex.EncodeToString(packfile.BlockKey(unknown.ref.GetHash()))
	listed, err := NewUnknownRefs(source, strings.NewReader("hyperline-world "+list+" null\n"))
	if err != nil {
		t.Fatal(err)
	}
	sources := []Source{corruptSource{Source: listed, bad: bad.ref}}

	// Every run opens the target afresh, as a restart does.
	proofs := store_kvtx_inmem.NewStore()
	index := store_kvtx_inmem.NewStore()
	graph := NewGraphStream(client, s3test.BucketName, "v2/graph/")
	pass := func(srcs []Source) (*Result, *holeList, error) {
		target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: index})
		defer target.Close()
		if err := target.BuildIndex(ctx, 2, nil); err != nil {
			t.Fatal(err)
		}
		holes := &holeList{reasons: make(map[string]string)}
		result, err := Copy(ctx, &Options{
			Roots:   []*block.BlockRef{root.ref},
			Target:  smallPacks{target},
			Sources: srcs,
			Proofs:  proofs,
			Graph:   graph,
			Holes:   holes.add,
			Uploads: 3,
		})
		return result, holes, err
	}

	// Fail every pack after the first, past the client's retries. Packs may
	// land around the failure, but no proof may lead them.
	var mtx sync.Mutex
	packs := 0
	bucket.FailPut(func(key string) bool {
		mtx.Lock()
		defer mtx.Unlock()
		if !strings.HasPrefix(key, "v2/packs/") {
			return false
		}
		packs++
		return packs > 1
	})
	if _, _, err := pass(sources); err == nil {
		t.Fatal("a failed pack must fail the run")
	}
	checkProofs(t, ctx, client, proofs, blocks)
	bucket.FailPut(nil)

	// Resume. The holes keep every block above them unproven.
	result, holes, err := pass(sources)
	if err != nil {
		t.Fatal(err)
	}
	if result.Complete {
		t.Fatal("a copy with holes is not complete")
	}
	want := map[string]string{
		missing.ref.MarshalString(): ReasonMissing,
		unknown.ref.MarshalString(): ReasonRefsUnknown,
		bad.ref.MarshalString():     ReasonCorrupt,
	}
	if len(holes.reasons) != len(want) {
		t.Fatalf("holes: %v", holes.reasons)
	}
	for ref, reason := range want {
		if holes.reasons[ref] != reason {
			t.Fatalf("hole %s: %q, want %q", ref, holes.reasons[ref], reason)
		}
	}
	proven := provenRefs(t, ctx, proofs, blocks)
	for _, b := range []*testBlock{root, left, right, shared, missing, unknown, bad} {
		if slices.Contains(proven, b) {
			t.Fatalf("block %q is proven over a hole", b.data)
		}
	}
	if !slices.Contains(proven, filler) || !slices.Contains(proven, other) {
		t.Fatalf("blocks with no hole stay unproven: %d proven", len(proven))
	}
	checkProofs(t, ctx, client, proofs, blocks)

	// A pull answers the holes, with the block a pack calls a leaf carrying
	// its true refs. The leaf below it is walked only now.
	path := filepath.Join(t.TempDir(), "blocks.frames")
	writeFrames(t, path, missing, unknown, bad)
	frames, err := OpenFrameStore([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	defer frames.Close()
	result, holes, err = pass(append(sources, frames))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Complete || len(holes.reasons) != 0 {
		t.Fatalf("copy not complete: %+v, holes %v", result, holes.reasons)
	}
	checkProofs(t, ctx, client, proofs, blocks)
	if got := provenRefs(t, ctx, proofs, blocks); len(got) != len(blocks) {
		t.Fatalf("%d of %d blocks proven", len(got), len(blocks))
	}

	// The graph stream records every block with its true refs.
	seen := make(map[string]int)
	err = graph.Scan(ctx, func(r *GraphRecord) error {
		seen[r.GetRef().MarshalString()] = len(r.GetRefs())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range blocks {
		if n, ok := seen[b.ref.MarshalString()]; !ok || n != len(b.refs) {
			t.Fatalf("graph stream on %q: %d refs, found %v", b.data, n, ok)
		}
	}

	// A finished copy reads nothing and writes nothing.
	puts := bucket.Puts()
	result, _, err = pass(nil)
	if err != nil || !result.Complete || result.Held != 0 {
		t.Fatalf("repeat pass: %+v, %v", result, err)
	}
	if bucket.Puts() != puts {
		t.Fatal("a finished copy wrote")
	}

	// A spent budget stops a walk as an error, not as a hole.
	meter := NewMeter(client, 1, 1)
	metered := block_store_s3.NewPackStore(le, meter, s3test.BucketName, "src/", &block_store_s3.PackStoreOptions{KeepPacks: true})
	defer metered.Close()
	_, err = metered.GetStoredBlock(ctx, root.ref)
	if err == nil {
		t.Fatal("a spent budget must stop the read")
	}
	if _, reason, stop := readFrom(ctx, metered, root.ref); stop == nil {
		t.Fatalf("spent budget became a hole: %q", reason)
	}
}

// buildTestMeasureDB creates a work/measure.db-shaped SQLite database with
// cache(ref, data) and edges(child, parent) rows for blocks.
func buildTestMeasureDB(t *testing.T, blocks ...*testBlock) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "measure.db")
	st, err := store_kvtx_sqlite.OpenWithPragmas(t.Context(), path, "scratch", store_kvtx_sqlite.Pragmas{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := st.GetDB()
	if _, err := db.Exec(`CREATE TABLE cache(ref TEXT PRIMARY KEY, data BLOB NOT NULL);
CREATE TABLE edges(child TEXT NOT NULL, parent TEXT NOT NULL, PRIMARY KEY(child, parent));`); err != nil {
		t.Fatal(err)
	}
	for _, b := range blocks {
		raw, err := block.EncodeBlockObject(b.data, b.refs, true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO cache(ref, data) VALUES(?, ?)", b.ref.MarshalString(), raw); err != nil {
			t.Fatal(err)
		}
		for _, child := range b.refs {
			if _, err := db.Exec("INSERT INTO edges(child, parent) VALUES(?, ?)", child.MarshalString(), b.ref.MarshalString()); err != nil {
				t.Fatal(err)
			}
		}
	}
	return path
}

// TestCacheFirstMeasureDBAndZeroB2Reads verifies that blocks present in Step
// 0's work/measure.db cache are served without touching the B2/S3 source, and
// written in graph order under world/v3/hyperline-world/packs/.
func TestCacheFirstMeasureDBAndZeroB2Reads(t *testing.T) {
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	block_store_s3.SetPackGraphOrder(true)

	leaf := newTestBlock(t, "leaf-block")
	mid := newTestBlock(t, "mid-block", leaf)
	root := newTestBlock(t, "root-block", mid)

	// Populate measure.db with all 3 blocks.
	measurePath := buildTestMeasureDB(t, root, mid, leaf)
	cacheSrc, err := measurecache.Open(ctx, measurePath)
	if err != nil {
		t.Fatal(err)
	}
	defer cacheSrc.Close()

	// Wrap a remote B2/S3 source in RateLimitedObjectStore to prove zero GETs hit it.
	_, client := s3test.New(t)
	limiter := NewRateLimitedObjectStore(client, 10)
	remoteSrc := block_store_s3.NewPackStore(le, limiter, s3test.BucketName, "src/", &block_store_s3.PackStoreOptions{
		KeepPacks: true,
		Index:     store_kvtx_inmem.NewStore(),
	})
	defer remoteSrc.Close()

	targetPrefix := "world/v3/hyperline-world/packs/"
	target := block_store_s3.NewPackStore(le, client, s3test.BucketName, targetPrefix, &block_store_s3.PackStoreOptions{
		KeepPacks:  true,
		Index:      store_kvtx_inmem.NewStore(),
		SoleWriter: true,
	})
	defer target.Close()

	result, err := Copy(ctx, &Options{
		Roots:   []*block.BlockRef{root.ref},
		Target:  target,
		Sources: []Source{cacheSrc, remoteSrc},
		Proofs:  store_kvtx_inmem.NewStore(),
		Holes:   func(*block.BlockRef, string) error { return nil },
	})
	if err != nil || !result.Complete {
		t.Fatalf("cache-first copy failed: res=%+v err=%v", result, err)
	}
	if cacheSrc.Hits() != 3 {
		t.Fatalf("measure cache hits = %d, want 3", cacheSrc.Hits())
	}
	if limiter.Requests() != 0 {
		t.Fatalf("B2/S3 source received %d requests, want 0", limiter.Requests())
	}

	// Verify all 3 blocks are readable from the target store under world/v3/.
	for _, b := range []*testBlock{root, mid, leaf} {
		sb, err := target.GetStoredBlock(ctx, b.ref)
		if err != nil || sb == nil || !bytes.Equal(sb.Data, b.data) {
			t.Fatalf("target missing block %q: sb=%v err=%v", b.data, sb, err)
		}
	}
}

// slowDownObjectStore returns HTTP 503 SlowDown on the failAt-th request.
type slowDownObjectStore struct {
	block_store_s3.ObjectStore
	failAt int32
	calls  atomic.Int32
}

func (s *slowDownObjectStore) GetObject(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	if s.calls.Add(1) >= s.failAt {
		return nil, &block_store_s3.StatusError{Method: "GET", Bucket: bucket, Key: key, StatusCode: http.StatusServiceUnavailable, Code: "SlowDown"}
	}
	return s.ObjectStore.GetObject(ctx, bucket, key)
}

func (s *slowDownObjectStore) GetObjectRange(ctx context.Context, bucket, key string, off int64, length int) ([]byte, error) {
	if s.calls.Add(1) >= s.failAt {
		return nil, &block_store_s3.StatusError{Method: "GET", Bucket: bucket, Key: key, StatusCode: http.StatusServiceUnavailable, Code: "SlowDown"}
	}
	return s.ObjectStore.GetObjectRange(ctx, bucket, key, off, length)
}

// TestRateLimitedSourceStopsOnFirstSlowDown verifies RateLimitedObjectStore
// latches on the first HTTP 503 SlowDown and stops Copy immediately.
func TestRateLimitedSourceStopsOnFirstSlowDown(t *testing.T) {
	ctx := t.Context()
	_, client := s3test.New(t)
	inner := &slowDownObjectStore{ObjectStore: client, failAt: 1}
	limiter := NewRateLimitedObjectStore(inner, 0)

	// First request hits 503 SlowDown and latches.
	_, err := limiter.GetObjectRange(ctx, s3test.BucketName, "packs/p1", 0, 10)
	if !errors.Is(err, ErrSlowDown) {
		t.Fatalf("first 503 err = %v, want ErrSlowDown", err)
	}
	if !limiter.SlowedDown() {
		t.Fatal("limiter did not latch SlowedDown")
	}

	// Second request fails immediately without hitting the underlying store.
	before := inner.calls.Load()
	_, err = limiter.GetObjectRange(ctx, s3test.BucketName, "packs/p2", 0, 10)
	if !errors.Is(err, ErrSlowDown) {
		t.Fatalf("second call err = %v, want ErrSlowDown", err)
	}
	if inner.calls.Load() != before {
		t.Fatalf("latched limiter still called underlying store: %d -> %d", before, inner.calls.Load())
	}

	// readFrom treats ErrSlowDown as a fatal walk stop, never as a hole.
	le := logrus.NewEntry(logrus.New())
	srcStore := block_store_s3.NewPackStore(le, limiter, s3test.BucketName, "src/", &block_store_s3.PackStoreOptions{KeepPacks: true})
	defer srcStore.Close()
	b := newTestBlock(t, "x")
	if _, reason, stop := readFrom(ctx, srcStore, b.ref); !errors.Is(stop, ErrSlowDown) {
		t.Fatalf("readFrom on SlowDown = reason=%q stop=%v, want ErrSlowDown", reason, stop)
	}
}

// countingSource counts reads per block ref for catch-up pruning verification.
type countingSource struct {
	blocks map[string]*block.StoredBlock
	mtx    sync.Mutex
	reads  map[string]int
}

func (s *countingSource) GetStoredBlock(_ context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	k := ref.MarshalString()
	s.mtx.Lock()
	if s.reads == nil {
		s.reads = make(map[string]int)
	}
	s.reads[k]++
	s.mtx.Unlock()
	return s.blocks[k], nil
}

// TestCatchUpSkipsProvenAndBuildsAccountStore verifies a catch-up walk skips
// what an earlier pass proved, preserves h/priv and so/ rows, and populates
// collector child lists in the output SQLite account store.
func TestCatchUpSkipsProvenAndBuildsAccountStore(t *testing.T) {
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())

	// Build two HEAD graphs sharing a subtree:
	// H0: root0 -> shared -> leaf
	// H1: root1 -> [shared, newLeaf]
	leaf := newTestBlock(t, "leaf")
	shared := newTestBlock(t, "shared", leaf)
	root0 := newTestBlock(t, "root0", shared)
	newLeaf := newTestBlock(t, "newLeaf")
	root1 := newTestBlock(t, "root1", shared, newLeaf)

	allBlocks := []*testBlock{leaf, shared, root0, newLeaf, root1}
	srcMap := make(map[string]*block.StoredBlock, len(allBlocks))
	for _, b := range allBlocks {
		srcMap[b.ref.MarshalString()] = &block.StoredBlock{
			Data:       b.data,
			Refs:       b.refs,
			RefsSource: block.RefsAsserted,
		}
	}

	// Seed a source SQLite account store with h/priv, so/, and unrelated rows.
	srcAcct, err := store_kvtx_sqlite.OpenWithPragmas(ctx, filepath.Join(t.TempDir(), "src-acct.db"), "kv", store_kvtx_sqlite.Pragmas{WithoutRowID: true})
	if err != nil {
		t.Fatal(err)
	}
	defer srcAcct.Close()
	err = kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
		return srcAcct.NewTransaction(ctx, true)
	}, func(ctx context.Context, tx kvtx.Tx) error {
		if err := tx.Set(ctx, []byte("h/priv/identity"), []byte("secret-key")); err != nil {
			return err
		}
		if err := tx.Set(ctx, []byte("so/world/head"), []byte("head-val")); err != nil {
			return err
		}
		return tx.Set(ctx, []byte("other/skip"), []byte("ignored"))
	})
	if err != nil {
		t.Fatal(err)
	}

	// Open the rebuilt output SQLite account store and preserve h/priv + so/.
	dstAcct, err := store_kvtx_sqlite.OpenWithPragmas(ctx, filepath.Join(t.TempDir(), "dst-acct.db"), "kv", store_kvtx_sqlite.Pragmas{WithoutRowID: true})
	if err != nil {
		t.Fatal(err)
	}
	defer dstAcct.Close()
	tx, err := dstAcct.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := tx.Set(ctx, []byte("so/deleted/head"), []byte("from an earlier pass")); err != nil {
		t.Fatal(err)
	}
	if _, err := PreserveAccountRows(ctx, store_kvtx_inmem.NewStore(), tx); err == nil {
		t.Fatal("took the rows of a source without a private key")
	}
	preserved, err := PreserveAccountRows(ctx, srcAcct, tx)
	if err != nil || preserved != 2 {
		t.Fatalf("PreserveAccountRows = %d, %v; want 2", preserved, err)
	}
	if found, err := tx.Exists(ctx, []byte("so/deleted/head")); err != nil || found {
		t.Fatalf("a row the source deleted is still there: %t, %v", found, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	_, client := s3test.New(t)
	target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "world/v3/hyperline-world/packs/", &block_store_s3.PackStoreOptions{
		KeepPacks:  true,
		Index:      store_kvtx_inmem.NewStore(),
		SoleWriter: true,
	})
	defer target.Close()

	// Pass 1 (H0): copy root0 -> shared -> leaf and record child lists.
	proofs := store_kvtx_inmem.NewStore()
	src1 := &countingSource{blocks: srcMap}
	res1, err := Copy(ctx, &Options{
		Roots:   []*block.BlockRef{root0.ref},
		Target:  target,
		Sources: []Source{src1},
		Proofs:  proofs,
		Holes:   func(*block.BlockRef, string) error { return nil },
		BeforeWrite: func(ctx context.Context, batch []*block.PutBatchEntry) error {
			return RecordChildLists(ctx, dstAcct, batch)
		},
	})
	if err != nil || !res1.Complete || res1.Written != 3 {
		t.Fatalf("H0 pass failed: res=%+v err=%v", res1, err)
	}

	// Pass 2 (catch-up from H1 with the same proofs): must stop at shared.
	src2 := &countingSource{blocks: srcMap}
	res2, err := Copy(ctx, &Options{
		Roots:   []*block.BlockRef{root1.ref},
		Target:  target,
		Sources: []Source{src2},
		Proofs:  proofs,
		Holes:   func(*block.BlockRef, string) error { return nil },
		BeforeWrite: func(ctx context.Context, batch []*block.PutBatchEntry) error {
			return RecordChildLists(ctx, dstAcct, batch)
		},
	})
	if err != nil || !res2.Complete || res2.Written != 2 {
		t.Fatalf("H1 catch-up failed: res=%+v err=%v", res2, err)
	}
	if src2.reads[shared.ref.MarshalString()] != 0 || src2.reads[leaf.ref.MarshalString()] != 0 {
		t.Fatalf("catch-up read a proven subtree: reads=%v", src2.reads)
	}

	// Verify h/priv and so/ rows were preserved and collector child lists are populated.
	rtx, err := dstAcct.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	if v, ok, err := rtx.Get(ctx, []byte("h/priv/identity")); err != nil || !ok || string(v) != "secret-key" {
		t.Fatalf("h/priv/identity = %q, %v, %v", v, ok, err)
	}
	if v, ok, err := rtx.Get(ctx, []byte("so/world/head")); err != nil || !ok || string(v) != "head-val" {
		t.Fatalf("so/world/head = %q, %v, %v", v, ok, err)
	}
	if _, ok, err := rtx.Get(ctx, []byte("other/skip")); err != nil || ok {
		t.Fatalf("other/skip should not be copied: ok=%v err=%v", ok, err)
	}
	rec := volume_kvtx.OpenRecords(rtx)
	for _, b := range allBlocks {
		kids, src, err := rec.GetChildList(ctx, b.ref)
		if err != nil || src != block.RefsAsserted || len(kids) != len(b.refs) {
			t.Fatalf("child list for %q: len=%d src=%v err=%v; want %d RefsAsserted", b.data, len(kids), src, err, len(b.refs))
		}
	}
}
