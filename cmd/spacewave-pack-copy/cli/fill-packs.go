//go:build !js && !wasip1

package packcopy_cli

import (
	"cmp"
	"context"
	"maps"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	"github.com/s4wave/spacewave/db/block/packcopy/measurecache"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	"github.com/s4wave/spacewave/db/packfile"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
	"github.com/sirupsen/logrus"
)

// fillPacksArgs configures a directory of packs that hold some of the
// source's blocks under pack ids the source index does not name, such as a
// host's block fill cache. A copy reads them by hash after the Volume files
// and before the source's packs.
type fillPacksArgs struct {
	// dir is the directory of finalized packs, named <seq>-<id>.pack.
	dir string
}

// flags binds the fill packs' flags.
func (a *fillPacksArgs) flags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:        "fill-packs",
			Usage:       "finalized packs, <seq>-<id>.pack, found by their own indexes, such as a host's block cache; read before --local-packs, never written",
			Destination: &a.dir,
		},
	}
}

// fillPacks serves blocks from the fill packs by hash. See HashPacks.
type fillPacks struct {
	// src reads the blocks, withholding the refs --unknown-refs lists.
	src packcopy.BatchSource
	// packs locates and reads the blocks.
	packs *packcopy.HashPacks
}

// open reads the packs' indexes, or returns nil when no directory is set.
// unknown, if set, withholds the refs of the listed blocks, as for the
// source's packs: a cache filled from those packs copied their refs.
func (a *fillPacksArgs) open(ctx context.Context, le *logrus.Entry, unknown *packcopy.UnknownRefs) (*fillPacks, error) {
	// Read every finalized pack's index, unless no directory is set.
	if a.dir == "" {
		return nil, nil
	}
	start := time.Now()
	packs, err := packcopy.OpenHashPacks(ctx, a.dir, 0)
	if err != nil {
		return nil, errors.Wrap(err, "open --fill-packs")
	}
	f := &fillPacks{src: packs, packs: packs}
	if unknown != nil {
		f.src = unknown.Wrap(packs)
	}
	le.WithFields(logrus.Fields{
		"packs":      packs.Packs(),
		"blocks":     packs.Blocks(),
		"unreadable": packs.Unreadable(),
		"dups":       packs.Dups(),
		"took":       time.Since(start).Round(time.Millisecond).String(),
	}).Info("opened the fill packs")
	return f, nil
}

// IsLocal reports that the packs are on local disk.
func (f *fillPacks) IsLocal() bool { return true }

// GetStoredBlock reads one block, or none.
func (f *fillPacks) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return f.src.GetStoredBlock(ctx, ref)
}

// GetStoredBlockBatch reads the blocks the packs hold, answering every other
// ref with no block.
func (f *fillPacks) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	return f.src.GetStoredBlockBatch(ctx, refs, fn)
}

// LocateBlocks reports the blocks the packs hold.
func (f *fillPacks) LocateBlocks(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return f.packs.LocateBlocks(ctx, refs)
}

// fields returns the packs' counts for the progress log, named as the local
// replica's are.
func (f *fillPacks) fields() logrus.Fields {
	dir := f.packs.Dir()
	return logrus.Fields{
		"fill-hits":       f.packs.Hits(),
		"fill-hit-bytes":  f.packs.HitBytes(),
		"fill-reads":      dir.Reads(),
		"fill-read-bytes": dir.Bytes(),
		"fill-missing":    dir.Missing(),
		"fill-short":      dir.Short(),
		"fill-errors":     f.packs.Errors(),
	}
}

// close releases the packs.
func (f *fillPacks) close() {
	_ = f.packs.Close()
}

// fillMeasureArgs configures the fill-packs command.
type fillMeasureArgs struct {
	// fill is the directory of fill packs.
	fill fillPacksArgs
	// verify is the number of blocks to read and verify.
	verify int
}

// fillMeasureFlags binds the flags of the fill-packs command.
func (a *Args) fillMeasureFlags(m *fillMeasureArgs) []cli.Flag {
	return append(m.fill.flags(),
		&cli.StringFlag{Name: "store-id", Usage: "block store id whose pack index the index file holds", Destination: &a.StoreID, Required: true},
		&cli.StringFlag{Name: "source-index", Usage: "the source's pack index file, opened read-only beside its writer", Destination: &a.SourceIndex, Required: true},
		&cli.StringFlag{Name: "index-table", Usage: "table of the pack index file", Value: defaultIndexTable, Destination: &a.IndexTable},
		&cli.StringFlag{Name: "measure-cache", Usage: "measure.db cache, opened read-only; its blocks are left out of the misses", Destination: &a.MeasureCache},
		&cli.IntFlag{Name: "verify", Usage: "fill pack blocks to read, decode and check against their hash", Value: 2000, Destination: &m.verify},
	)
}

// fillTally counts index rows and the bytes their extents record.
type fillTally struct {
	rows, bytes, held, heldBytes uint64
}

// add counts one row, held or not.
func (t *fillTally) add(size uint32, held bool) {
	t.rows++
	t.bytes += uint64(size)
	if held {
		t.held++
		t.heldBytes += uint64(size)
	}
}

// fields returns the tally under a name prefix.
func (t *fillTally) fields(name string) logrus.Fields {
	frac := func(n, d uint64) float64 {
		if d == 0 {
			return 0
		}
		return float64(n) / float64(d)
	}
	return logrus.Fields{
		name + "-rows":            t.rows,
		name + "-bytes":           t.bytes,
		name + "-held":            t.held,
		name + "-held-bytes":      t.heldBytes,
		name + "-held-frac":       frac(t.held, t.rows),
		name + "-held-bytes-frac": frac(t.heldBytes, t.bytes),
	}
}

// runFillMeasure measures what the fill packs would serve a copy, writing
// nothing. Over every block the source index places, and over those the
// measure cache does not hold, which a copy would otherwise read from the
// source bucket, it counts the blocks and extent bytes the fill packs hold.
// It then reads a sample of fill pack blocks through the copy's read path and
// counts those that decode and match their hash.
func (a *Args) runFillMeasure(m *fillMeasureArgs) error {
	// Stop on a signal.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	le := logrus.NewEntry(logrus.StandardLogger())
	fields, err := a.measureFill(ctx, le, m)
	if err != nil {
		return err
	}
	le.WithFields(fields).Info("measured the fill packs")
	return nil
}

// measureFill returns runFillMeasure's counts.
func (a *Args) measureFill(ctx context.Context, le *logrus.Entry, m *fillMeasureArgs) (logrus.Fields, error) {
	// Require the packs.
	if m.fill.dir == "" {
		return nil, errors.New("give --fill-packs")
	}

	// Read the fill packs' indexes and report the map's heap.
	fill, err := m.fill.open(ctx, le, nil)
	if err != nil {
		return nil, err
	}
	defer fill.close()
	var mem runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mem)
	le.WithField("heap-bytes", mem.HeapAlloc).Info("placed the fill pack blocks")

	// Collect the blocks the measure cache holds.
	var cached map[packcopy.KeyTail]struct{}
	if a.MeasureCache != "" {
		mc, err := measurecache.Open(ctx, a.MeasureCache)
		if err != nil {
			return nil, err
		}
		cached = make(map[packcopy.KeyTail]struct{})
		err = mc.ScanRefs(ctx, func(ref *block.BlockRef) error {
			if tail, ok := packcopy.KeyTailOf(packfile.BlockKey(ref.GetHash())); ok {
				cached[tail] = struct{}{}
			}
			return nil
		})
		_ = mc.Close()
		if err != nil {
			return nil, err
		}
		le.WithField("cached", len(cached)).Info("read the measure cache refs")
	}

	// Count the index's blocks the fill packs hold, all and uncached.
	index, err := store_kvtx_sqlite.OpenWithPragmas(ctx, a.SourceIndex, cmp.Or(a.IndexTable, defaultIndexTable), store_kvtx_sqlite.Pragmas{ReadOnly: true})
	if err != nil {
		return nil, errors.Wrap(err, "open --source-index")
	}
	defer index.Close()
	var all, misses fillTally
	var unsized uint64
	sourceIndex := kvtx_prefixer.NewPrefixer(index, block_store_s3.PackIndexPrefix(a.StoreID))
	err = block_store_s3.ScanIndexedBlocks(ctx, sourceIndex, func(key []byte, size uint32) error {
		// Tally the row overall, and as a miss when the cache lacks it.
		tail, _ := packcopy.KeyTailOf(key)
		_, held := fill.packs.Holds(tail)
		if size == 0 {
			unsized++
		}
		all.add(size, held)
		if _, ok := cached[tail]; !ok {
			misses.add(size, held)
		}
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "scan --source-index")
	}

	// Read a sample of fill pack blocks as a copy would.
	refs, err := fill.packs.SampleRefs(ctx, m.verify)
	if err != nil {
		return nil, err
	}
	var verified uint64
	err = fill.GetStoredBlockBatch(ctx, refs, func(_ int, stored *block.StoredBlock, _ error) error {
		if stored != nil {
			verified++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Report the fractions.
	fields := logrus.Fields{
		"index-unsized":  unsized,
		"verify-sampled": len(refs),
		"verify-ok":      verified,
		"cache-scanned":  a.MeasureCache != "",
	}
	maps.Copy(fields, all.fields("index"))
	maps.Copy(fields, misses.fields("miss"))
	maps.Copy(fields, fill.fields())
	return fields, nil
}

// _ checks fillPacks is a local batch source.
var (
	_ packcopy.BatchSource = (*fillPacks)(nil)
	_ packcopy.LocalSource = (*fillPacks)(nil)
)
