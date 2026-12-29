package block

import (
	"encoding/binary"
	"iter"
)

// DecodedBlockResident is one live entry of a decoded-block cache scope.
type DecodedBlockResident struct {
	// RefKey is the block ref's MarshalKey encoding. BlockRef.UnmarshalVT
	// decodes it.
	RefKey string
	// TypeKey is the decoded block's DecodedBlockCacheTypeKey.
	TypeKey string
	// Cost is the budget the entry is charged, its reader metadata included.
	Cost int64
}

// decodedBlockResidentCopy is an entry copied out of a shard for the walk.
type decodedBlockResidentCopy struct {
	// key is the entry's pointer-free pool key.
	key decodedBlockPoolKey
	// refOff and refLen slice the entry's encoded RefKey from the shard's slab.
	refOff int
	refLen int
	// epochs are the invalidation epochs the entry was stored under.
	epochs decodedBlockCacheEpochs
	// durableGen is the removal generation of the read that admitted it.
	durableGen uint64
	// cost is the budget the entry is charged.
	cost int64
}

// decodedBlockResidentSlab holds one shard's copied entries and one immutable
// string slab containing all of their encoded RefKeys, keeping Resident at one
// string allocation per shard instead of one per entry.
type decodedBlockResidentSlab struct {
	// copies holds the shard's entries belonging to the walked scope.
	copies []decodedBlockResidentCopy
	// refs stores each entry's encoded RefKey bytes concatenated once.
	refs string
}

// Resident returns the scope's live entries: each one a Lookup of the same
// key would hit when the walk reaches it. Every entry in the pool came from a
// durable read, so the walk lists only blocks a durable store held. A ref
// stored under several types or transforms appears once for each.
//
// The walk visits one shard at a time. It copies the shard's entries of this
// scope out under the shard's read lock and yields them with the lock
// released, so a slow consumer never holds a shard, and it keeps one shard's
// copies at a time. Entries stored or evicted during the walk may or may not
// appear. A closed or disabled scope yields nothing.
func (c *DecodedBlockCache) Resident() iter.Seq[DecodedBlockResident] {
	return func(yield func(DecodedBlockResident) bool) {
		// Yield nothing for a scope that serves no lookups.
		if !c.enabled() {
			return
		}

		// Walk the shards, copying out this scope's entries and yielding the
		// live ones.
		for slab := range c.pool.scopeCopies(c.id) {
			for _, e := range slab.copies {
				resident, ok := c.resident(e, slab.refs)
				if ok && !yield(resident) {
					return
				}
			}
		}
	}
}

// resident reports whether a copied entry would still hit Lookup and slices
// its encoded RefKey from slabRefs.
func (c *DecodedBlockCache) resident(e decodedBlockResidentCopy, slabRefs string) (DecodedBlockResident, bool) {
	// Skip an entry an invalidation or a removal outdated.
	refKey := slabRefs[e.refOff : e.refOff+e.refLen]
	ref := RefKey{
		hasDigest: e.key.hasDigest,
		hashType:  e.key.hashType,
		digest:    e.key.digest,
	}
	if !e.key.hasDigest {
		ref.extra = refKey
	}
	if e.epochs != c.epochs(ref) || removedSince(ref, e.durableGen) {
		return DecodedBlockResident{}, false
	}

	// Return the reported entry using the immutable slab substring.
	return DecodedBlockResident{
		RefKey:  refKey,
		TypeKey: c.pool.metaString(e.key.blockTypeID),
		Cost:    e.cost,
	}, true
}

// appendStandardRefKey appends a canonical 32-byte BlockRef identity matching
// BlockRef.MarshalKey to dst without allocating intermediate protobuf structs.
func appendStandardRefKey(dst []byte, hashType int32, digest [32]byte) []byte {
	// Encode the nested Hash message fields into a stack buffer.
	var hashBuf [48]byte
	hn := 0
	if hashType != 0 {
		hashBuf[hn] = 0x08
		hn++
		hn += binary.PutUvarint(hashBuf[hn:], uint64(int64(hashType))) //nolint:gosec // matches protobuf-go-lite varint encoding.
	}
	hashBuf[hn] = 0x12
	hn++
	hashBuf[hn] = 32
	hn++
	hn += copy(hashBuf[hn:], digest[:])

	// Wrap the Hash bytes in field 1 of BlockRef.
	dst = append(dst, 0x0a)
	var lenBuf [binary.MaxVarintLen64]byte
	ln := binary.PutUvarint(lenBuf[:], uint64(hn)) //nolint:gosec // hn is bounded by len(hashBuf).
	dst = append(dst, lenBuf[:ln]...)
	return append(dst, hashBuf[:hn]...)
}

// scopeCopies yields, one shard at a time, copies of the pool's entries
// belonging to scopeID. Each yielded slice is reused for the next shard, so
// the consumer must not keep it.
func (p *decodedBlockPool) scopeCopies(scopeID uint64) iter.Seq[decodedBlockResidentSlab] {
	return func(yield func(decodedBlockResidentSlab) bool) {
		var buf []decodedBlockResidentCopy
		var raw []byte
		for i := range p.shards {
			var refs string
			buf, raw, refs = p.shards[i].copyScope(scopeID, buf[:0], raw[:0])
			if !yield(decodedBlockResidentSlab{copies: buf, refs: refs}) {
				return
			}
		}
	}
}

// copyScope appends the shard's entries belonging to scopeID to buf and their
// encoded RefKeys to raw, returning one immutable string slab for the shard.
func (s *decodedBlockShard) copyScope(scopeID uint64, buf []decodedBlockResidentCopy, raw []byte) ([]decodedBlockResidentCopy, []byte, string) {
	// Collect matching entries and pack their RefKeys under the shard lock.
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	for key, e := range s.entries {
		if key.scopeID != scopeID {
			continue
		}
		off := len(raw)
		if key.hasDigest {
			raw = appendStandardRefKey(raw, key.hashType, key.digest)
		} else if s.extraRefs != nil {
			raw = append(raw, s.extraRefs.byID[key.extraRefID].value...)
		}
		buf = append(buf, decodedBlockResidentCopy{
			key:        key,
			refOff:     off,
			refLen:     len(raw) - off,
			epochs:     e.value.epochs,
			durableGen: e.value.durableGen,
			cost:       e.cost,
		})
	}

	// Skip allocating a slab string for shards holding no entries of scopeID.
	if len(raw) == 0 {
		return buf, raw, ""
	}
	return buf, raw, string(raw)
}
