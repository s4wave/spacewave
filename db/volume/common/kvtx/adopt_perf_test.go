package kvtx

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
)

// interruptAdopt cancels after a committed children slice.
type interruptAdopt struct {
	collectorStore
	// cancel stops the first pass at the durable cursor.
	cancel context.CancelFunc
	// phase tracks the last transaction attempt, including retries.
	phase block_gc.AdoptPhase
}

// AdoptProgress records the pass whose slice is about to commit.
func (s *interruptAdopt) AdoptProgress(p block_gc.AdoptProgress) {
	s.phase = p.Phase
}

// PaceAdopt interrupts only after UpdateUpkeep successfully commits.
func (s *interruptAdopt) PaceAdopt(ctx context.Context, took time.Duration) error {
	if s.phase == block_gc.AdoptPhase_ADOPT_PHASE_CHILDREN {
		s.cancel()
		return ctx.Err()
	}
	return s.collectorStore.PaceAdopt(ctx, took)
}

// TestAdoptBackgroundInterruptResumeAndConcurrentWrites verifies that paced
// background adoption handles mid-pass cancellation, resumes cleanly from its
// committed cursor while concurrent foreground writers mutate blocks and roots,
// and finishes with exact counts and readable live blocks.
func TestAdoptBackgroundInterruptResumeAndConcurrentWrites(t *testing.T) {
	// Open an unadopted Volume backed by s4db.
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "adopt-resume.s4db")
	db, err := s4db.Open(dbPath, s4db.Options{CacheBytes: 512 << 10})
	if err != nil {
		t.Fatalf("s4db.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	setUnadopted(t, db)
	v, _ := openUnadoptedVolume(t, db)

	// Build a 1,200-leaf / 300-internal DAG with shared children.
	const (
		numLeaves   = 1200
		numInternal = 300
		fanout      = 16
	)
	leaves := make([]*block.BlockRef, numLeaves)
	leafData := make([][]byte, numLeaves)
	entries := make([]*block.PutBatchEntry, 0, 256)
	for i := range numLeaves {
		data := make([]byte, 128)
		binary.LittleEndian.PutUint64(data[0:8], uint64(i))
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		leaves[i], leafData[i] = ref, data
		entries = append(entries, &block.PutBatchEntry{Ref: ref, Data: data, RefsKnown: true})
		if len(entries) == 256 || i == numLeaves-1 {
			if _, err := v.PutBlockBatch(ctx, entries); err != nil {
				t.Fatalf("PutBlockBatch leaves: %v", err)
			}
			entries = entries[:0]
		}
	}

	var roots []block.NamedRoot
	for i := range numInternal {
		refs := make([]*block.BlockRef, 0, fanout)
		seen := make(map[int]struct{}, fanout)
		for j := range 4 {
			idx := i*4 + j
			seen[idx] = struct{}{}
			refs = append(refs, leaves[idx])
		}
		for j := range fanout - 4 {
			idx := (i*7 + j*13) % numLeaves
			if _, ok := seen[idx]; ok {
				continue
			}
			seen[idx] = struct{}{}
			refs = append(refs, leaves[idx])
		}
		data := make([]byte, 96)
		binary.LittleEndian.PutUint64(data[0:8], uint64(i))
		binary.LittleEndian.PutUint64(data[8:16], 0x55aa55aa)
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, &block.PutBatchEntry{Ref: ref, Data: data, Refs: refs, RefsKnown: true})
		roots = append(roots, block.NamedRoot{Name: fmt.Sprintf("r-%03d", i), Ref: ref})
		if len(entries) == 128 || i == numInternal-1 {
			if _, err := v.PutBlockBatch(ctx, entries); err != nil {
				t.Fatalf("PutBlockBatch internal: %v", err)
			}
			entries = entries[:0]
		}
	}
	if err := v.SetBucketRoots(ctx, "b", nil, roots); err != nil {
		t.Fatalf("SetBucketRoots: %v", err)
	}

	// Interrupt at a committed cursor, then drop all in-memory cache state.
	intCtx, cancel := context.WithCancel(block.WithBackground(withBackgroundAdopt(ctx)))
	defer cancel()
	stop := &interruptAdopt{collectorStore: collectorStore{v: v}, cancel: cancel}
	if _, err := block_gc.Adopt(intCtx, stop, v.now); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation during children pass, got %v", err)
	}
	state := livenessState(t, v)
	cursor := state.GetAdoptCursor()
	if state.GetAdoption() != block_gc.Adoption_ADOPTION_ADOPTING || cursor.GetPhase() != block_gc.AdoptPhase_ADOPT_PHASE_CHILDREN || len(cursor.GetAfter()) == 0 {
		t.Fatalf("missing committed children cursor: %v", cursor)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen the same file and require the saved position before resuming.
	reopened, err := s4db.Open(dbPath, s4db.Options{CacheBytes: 512 << 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	// Keep the saved state without starting a competing automatic adoption.
	v, vclk := openConfVolume(t, reopened, &store_kvtx.Config{PreserveCollectorFrees: true})
	auditCollector(t, v, true)
	if got := livenessState(t, v).GetAdoptCursor(); got.GetPhase() != cursor.GetPhase() || !bytes.Equal(got.GetAfter(), cursor.GetAfter()) {
		t.Fatalf("cursor changed on reopen: %v, want %v", got, cursor)
	}

	// Start concurrent foreground writes while adoption resumes.
	fgCtx, fgCancel := context.WithCancel(ctx)
	var fgWG sync.WaitGroup
	var fgErr atomic.Value
	fgWG.Add(1)
	go func() {
		defer fgWG.Done()
		var prev *block.BlockRef
		for seq := uint64(1); fgCtx.Err() == nil; seq++ {
			buf := make([]byte, 64)
			binary.LittleEndian.PutUint64(buf[0:8], seq)
			binary.LittleEndian.PutUint64(buf[8:16], 0x99887766)
			ref, err := block.BuildBlockRef(buf, nil)
			if err != nil {
				fgErr.Store(err)
				return
			}
			err = v.SetBucketRoots(fgCtx, "fg", []*block.PutBatchEntry{{
				Ref: ref, Data: buf, RefsKnown: true,
			}}, []block.NamedRoot{{Name: "live", Previous: prev, Ref: ref}})
			if err != nil && fgCtx.Err() == nil {
				fgErr.Store(err)
				return
			}
			if err == nil {
				prev = ref
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()

	// Second pass: resume paced background adoption to completion.
	if _, err := v.Adopt(withBackgroundAdopt(ctx)); err != nil {
		fgCancel()
		fgWG.Wait()
		t.Fatalf("resumed Adopt err = %v", err)
	}
	fgCancel()
	fgWG.Wait()
	if v := fgErr.Load(); v != nil {
		t.Fatalf("concurrent writer err: %v", v)
	}

	// Advance past grace, collect, audit exact counts, and verify live block reads.
	vclk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)
	requireAudit(t, v, 0)
	for i := 0; i < numLeaves; i++ {
		got, found, err := v.GetBlock(ctx, leaves[i])
		if err != nil || !found || !bytes.Equal(got, leafData[i]) {
			t.Fatalf("leaf %d: found=%v err=%v", i, found, err)
		}
	}
}
