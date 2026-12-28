//go:build !js && !wasip1

package packcopy_cli

import (
	"context"
	"sync/atomic"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/sirupsen/logrus"
)

// localPacksArgs configures a local replica of some of the source's packs,
// such as a copy of a host's pack log, which a copy reads after the measure
// cache and the Volume files and before the source bucket.
type localPacksArgs struct {
	// dir is the directory of finalized packs, named <seq>-<id>.pack.
	dir string
}

// flags binds the local packs' flags.
func (a *localPacksArgs) flags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name: "local-packs",
			Usage: "directory of copies of the source's finalized packs, <seq>-<id>.pack, " +
				"located through --source-index, read before the source bucket and never written",
			Destination: &a.dir,
		},
	}
}

// localPacks serves blocks from a local replica of some of the source's
// packs. The source index places each block in a pack by id, and the replica
// reads that extent from the file of the same id: a copy of the bucket's
// pack holds the block at the same offset. The files are opened read-only
// through PackDir, and the index's rows are only read. Its blocks are read,
// not held, so they prove nothing about the target.
//
// A block the index does not place and a pack whose file is absent answer no
// block. Any other failed read answers its error, so a block no later source
// serves either is not taken for one the source lacks. Concurrent reads of one block
// share one range read, as the PackStore's readPlaced does for any batch.
type localPacks struct {
	// src reads the blocks, withholding the refs --unknown-refs lists.
	src packcopy.BatchSource
	// store reads the packs through the index.
	store *block_store_s3.PackStore
	// dir serves the pack files.
	dir *packcopy.PackDir

	// strict is for a caller with no other source: an absent pack is an error
	// too, and the reads count as remote, which are tried again.
	strict bool

	// hits counts the blocks served.
	hits atomic.Uint64
	// hitBytes counts their bytes, which the bucket would have served.
	hitBytes atomic.Uint64
	// errs counts the failed reads.
	errs atomic.Uint64
}

// open opens the replica, or returns nil when no directory is set. index is
// the source's pack index, which the replica only reads. unknown, if set,
// withholds the refs of the listed blocks as for the bucket's packs.
func (a *localPacksArgs) open(le *logrus.Entry, index kvtx.Store, prefix string, unknown *packcopy.UnknownRefs) (*localPacks, error) {
	// Open the directory's listing, unless no directory is set.
	if a.dir == "" {
		return nil, nil
	}
	dir, err := packcopy.OpenPackDir(a.dir, prefix)
	if err != nil {
		return nil, errors.Wrap(err, "open --local-packs")
	}

	// Read the packs through the index alone, keeping its rows in memory.
	// Without a price list the store spans only small gaps, so it reads
	// little more from disk than the blocks.
	store := block_store_s3.NewPackStore(le.WithField("source", "local-packs"), dir, "", prefix, &block_store_s3.PackStoreOptions{
		KeepPacks:     true,
		Index:         index,
		ReadOnlyIndex: true,
		SoleWriter:    true,
		ExactReads:    true,
	})
	l := &localPacks{src: store, store: store, dir: dir}
	if unknown != nil {
		l.src = unknown.Wrap(store)
	}
	le.WithField("packs", dir.Packs()).Info("opened the local packs")
	return l, nil
}

// IsLocal reports that the replica is on local disk.
func (l *localPacks) IsLocal() bool { return !l.strict }

// GetStoredBlock reads one block, or none.
func (l *localPacks) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	var out *block.StoredBlock
	err := l.GetStoredBlockBatch(ctx, []*block.BlockRef{ref}, func(_ int, stored *block.StoredBlock, err error) error {
		out = stored
		return err
	})
	return out, err
}

// GetStoredBlockBatch reads the blocks the replica holds. It answers a failed
// read with its error and, unless strict, a block of an absent pack with none.
func (l *localPacks) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	// Read the batch, keeping apart an error of fn, which ends it.
	answered := make([]bool, len(refs))
	var fnErr error
	answer := func(i int, stored *block.StoredBlock, err error) error {
		// Count the answer.
		answered[i] = true
		switch {
		case err != nil && ctx.Err() != nil:
			return context.Cause(ctx)
		case !l.strict && errors.Is(err, block_store_s3.ErrNotFound):
			stored, err = nil, nil
		case err != nil:
			l.errs.Add(1)
			stored = nil
		case stored != nil:
			l.hits.Add(1)
			l.hitBytes.Add(uint64(len(stored.Data)))
		}
		fnErr = fn(i, stored, err)
		return fnErr
	}
	err := l.src.GetStoredBlockBatch(ctx, refs, answer)
	if err == nil || fnErr != nil || ctx.Err() != nil {
		return err
	}

	// A failed batch fails each block it did not answer.
	for i := range refs {
		if !answered[i] {
			if aerr := answer(i, nil, err); aerr != nil {
				return aerr
			}
		}
	}
	return nil
}

// fields returns the replica's counts for the progress log.
func (l *localPacks) fields() logrus.Fields {
	return logrus.Fields{
		"local-hits":       l.hits.Load(),
		"local-hit-bytes":  l.hitBytes.Load(),
		"local-reads":      l.dir.Reads(),
		"local-read-bytes": l.dir.Bytes(),
		"local-missing":    l.dir.Missing(),
		"local-short":      l.dir.Short(),
		"local-errors":     l.errs.Load(),
	}
}

// close releases the store and the directory.
func (l *localPacks) close() {
	l.store.Close()
	_ = l.dir.Close()
}

// _ checks localPacks is a local batch source.
var (
	_ packcopy.BatchSource = (*localPacks)(nil)
	_ packcopy.LocalSource = (*localPacks)(nil)
)
