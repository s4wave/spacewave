package packahead

import (
	"context"
	"os"
	"runtime"
	"sync"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/s4wave/spacewave/db/block/bloom"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/writer"
)

// packName names one finalized pack in the Log's directory.
type packName struct {
	// seq is the pack's sequence number.
	seq uint64
	// path is the pack's file.
	path string
	// id is the pack's id.
	id string
}

// packRead is a finalized pack opened ahead of the table: its file, its bloom
// filter and size, and the index that locates its values.
type packRead struct {
	// p is the pack, nil when err is set.
	p *pack
	// index locates the pack's values.
	index []*kvfile.IndexEntry
	// err is the failure to open or read the pack.
	err error
}

// packReads opens the finalized packs and reads their indexes in parallel,
// at most window packs ahead of the consumer, and hands them back in name
// order. The window bounds the indexes held in memory, so Open streams the
// packs instead of holding every index at once. Each read touches only its
// own pack, so reading ahead does not change what Open builds.
type packReads struct {
	// slots holds each pack's read, buffered so a reader never waits.
	slots []chan packRead
	// window holds a token for each pack read and not yet taken.
	window chan struct{}
	// cancel stops starting reads.
	cancel context.CancelFunc
	// done is closed once every started read has delivered.
	done chan struct{}
}

// readPacksAhead starts reading names, at most window at a time.
func readPacksAhead(names []packName, window int) *packReads {
	// Give each pack a slot the consumer takes in order.
	ctx, cancel := context.WithCancel(context.Background())
	r := &packReads{
		slots:  make([]chan packRead, len(names)),
		window: make(chan struct{}, max(window, 1)),
		cancel: cancel,
		done:   make(chan struct{}),
	}
	for i := range r.slots {
		r.slots[i] = make(chan packRead, 1)
	}

	// Start each read in order once the window has room, so the consumer's
	// next pack has always started.
	go func() {
		var wg sync.WaitGroup
		defer close(r.done)
		defer wg.Wait()
		for i, name := range names {
			select {
			case r.window <- struct{}{}:
			case <-ctx.Done():
				return
			}
			wg.Go(func() { r.slots[i] <- readPack(name) })
		}
	}()
	return r
}

// packReadWindow is how many packs Open reads ahead: one per processor, since
// each read is a file read followed by decoding and hashing.
func packReadWindow() int {
	return runtime.GOMAXPROCS(0)
}

// take returns pack i's read, waiting for it, and frees its place in the
// window. Take each pack once, in order.
func (r *packReads) take(i int) packRead {
	pr := <-r.slots[i]
	<-r.window
	return pr
}

// stop ends the reads and closes the packs read but never taken.
func (r *packReads) stop() {
	// Wait for the started reads to deliver.
	r.cancel()
	<-r.done

	// Close what no one took.
	for _, slot := range r.slots {
		select {
		case pr := <-slot:
			if pr.p != nil {
				_ = pr.p.f.Close()
			}
		default:
		}
	}
}

// readPack opens a finalized pack, reads its index with one read of its tail,
// and builds the bloom filter the upload sends. It touches no Log state.
func readPack(name packName) packRead {
	// Read the pack's index.
	f, err := os.Open(name.path) // #nosec G703 -- a pack name listed in the Log's directory.
	if err != nil {
		return packRead{err: err}
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return packRead{err: err}
	}
	index, err := packfile.ReadIndex(f, uint64(info.Size())) //nolint:gosec // non-negative.
	if err != nil {
		_ = f.Close()
		return packRead{err: err}
	}

	// Rebuild the bloom filter the upload sends.
	bf := writer.DefaultPolicy().NewBloomFilter(uint64(len(index)))
	for _, e := range index {
		bf.Add(e.GetKey())
	}
	encoded, err := bloom.NewBloom(bf).MarshalVT()
	if err != nil {
		_ = f.Close()
		return packRead{err: err}
	}
	p := &pack{seq: name.seq, path: name.path, f: f, state: packFinal, id: name.id, written: info.Size(), blocks: len(index), bloom: encoded}
	return packRead{p: p, index: index}
}
