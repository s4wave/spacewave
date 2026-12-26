package packahead

import (
	"os"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block/bloom"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/packahead/packtable"
	"github.com/s4wave/spacewave/db/packfile/writer"
)

// packName names one pack in the Log's directory.
type packName struct {
	// seq is the pack's sequence number.
	seq uint64
	// path is the pack's file.
	path string
	// ext is openExt, or packExt for a finalized pack.
	ext string
	// id is a finalized pack's id.
	id string
	// slot is the pack's index in Log.packSlots, which grows with seq.
	slot uint32
}

// loadPacks opens the finalized packs among names and loads their values into
// table. Each processor holds one pack's index and entries at a time.
func loadPacks(names []packName, table locationTable) ([]*pack, error) {
	return openPacks(names, func() func(packName) (*pack, error) {
		var entries []packtable.Entry
		return func(name packName) (*pack, error) { return loadPack(name, table, &entries) }
	})
}

// openPacks opens the finalized packs among names, one on each processor at a
// time, with the function that worker returns for each processor. It returns the
// packs at their places in names, or closes them and returns the error of the
// first that failed.
func openPacks(names []packName, worker func() func(packName) (*pack, error)) ([]*pack, error) {
	// Have each worker take the next pack until none is left or one failed.
	packs, errs := make([]*pack, len(names)), make([]error, len(names))
	var next atomic.Int64
	var failed atomic.Bool
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(names)) {
		wg.Go(func() {
			open := worker()
			for i := int(next.Add(1)) - 1; i < len(names) && !failed.Load(); i = int(next.Add(1)) - 1 {
				if names[i].ext != packExt {
					continue
				}
				if packs[i], errs[i] = open(names[i]); errs[i] != nil {
					failed.Store(true)
				}
			}
		})
	}
	wg.Wait()

	// Return the packs, unless one failed.
	if !failed.Load() {
		return packs, nil
	}
	var first error
	for i, p := range packs {
		if p != nil {
			_ = p.f.Close()
		}
		if first == nil && errs[i] != nil {
			first = errors.Wrapf(errs[i], "open pack %s", seqText(names[i].seq))
		}
	}
	return nil, first
}

// loadPack opens a finalized pack and loads the values its index locates into
// table. It lists them in entries, whose memory the caller's next pack reuses.
// Several packs may load at once, each with its own entries.
func loadPack(name packName, table locationTable, entries *[]packtable.Entry) (*pack, error) {
	// Read the pack's index.
	p, index, err := readPack(name)
	if err != nil {
		return nil, err
	}

	// Locate its values.
	*entries, err = p.appendEntries((*entries)[:0], index)
	if err != nil {
		_ = p.f.Close()
		return nil, err
	}
	table.Load(*entries)
	return p, nil
}

// readPack opens a finalized pack, reads its index with one read of its tail,
// and builds the bloom filter the upload sends. It touches no Log state.
func readPack(name packName) (*pack, []*kvfile.IndexEntry, error) {
	// Close the file unless the pack takes it.
	f, err := os.Open(name.path) // #nosec G703 -- a pack name listed in the Log's directory.
	if err != nil {
		return nil, nil, err
	}
	var p *pack
	defer func() {
		if p == nil {
			_ = f.Close()
		}
	}()

	// Read the pack's index.
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	index, err := packfile.ReadIndex(f, uint64(info.Size())) //nolint:gosec // non-negative.
	if err != nil {
		return nil, nil, err
	}

	// Rebuild the bloom filter the upload sends.
	bf := writer.DefaultPolicy().NewBloomFilter(uint64(len(index)))
	for _, e := range index {
		bf.Add(e.GetKey())
	}
	encoded, err := bloom.NewBloom(bf).MarshalVT()
	if err != nil {
		return nil, nil, err
	}
	p = &pack{
		seq: name.seq, slot: name.slot, path: name.path, f: f, state: packFinal, id: name.id,
		written: info.Size(), blocks: len(index), bloom: encoded,
	}
	return p, index, nil
}

// _ is a type assertion
var _ locationTable = (*packtable.Table)(nil)
