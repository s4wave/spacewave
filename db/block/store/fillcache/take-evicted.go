package block_store_fillcache

import (
	"context"

	"github.com/s4wave/spacewave/db/packfile/packahead"
)

// TakeEvicted appends the values a packahead eviction hands off before it
// unlinks their pack, so a block written past the packahead keep stays local
// until this cache evicts it. It is a packahead.Handoff.
//
// The values are copies of blocks the durable store holds: a Drain hands off
// only a pack its remote holds (PackAheadEvictFill.tla). The packahead Log
// encodes each value as the bucket's packs and this cache's packs do, under
// the same key, so it appends them as they are. A value the cache holds
// already is skipped. A value read in the packahead Log is marked read here,
// so this cache's eviction carries it forward.
//
// It waits for the append, without a sync, since a crash loses only copies,
// so the caller unlinks the pack only once the cache serves its values. Before
// the packs load it stores nothing and returns packcache.ErrUnavailable.
//
// Cost per call: one table lookup per value, one append of the values not
// held, and one table pass to mark the read ones.
func (c *Cache) TakeEvicted(ctx context.Context, values []packahead.EvictedValue) error {
	// Choose the values the cache lacks, and the keys read in the Log.
	blocks := make([]packahead.Block, 0, len(values))
	var read [][]byte
	for _, v := range values {
		if v.Read {
			read = append(read, v.Key)
		}
		if !c.packs.Has(v.Key) {
			blocks = append(blocks, v.Block)
		}
	}

	// Append them, then mark the read ones so eviction carries them.
	if len(blocks) != 0 {
		if err := c.packs.Put(ctx, blocks); err != nil {
			return err
		}
		c.counts.taken.Add(uint64(len(blocks)))
	}
	if len(read) != 0 {
		c.packs.MarkRead(read)
	}
	return nil
}

// _ is a type assertion
var _ packahead.Handoff = (*Cache)(nil).TakeEvicted
