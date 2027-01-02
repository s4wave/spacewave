package block

// PutBatchEntry describes one durable block write in a lower-layer batch.
type PutBatchEntry struct {
	// Ref is the expected content-addressed block reference.
	Ref *BlockRef
	// Data is the encoded block payload.
	Data []byte
	// Refs are outgoing walk block references recorded with this write.
	Refs []*BlockRef
	// HeldRefs are held-only block references (such as cross-bucket roots)
	// recorded beside Refs on format 13 stores.
	HeldRefs []*BlockRef
	// RefsKnown declares Refs complete, as PutOpts.RefsKnown does.
	RefsKnown bool
	// Tombstone marks the block ref as deleted.
	Tombstone bool
	// External marks a block whose bytes the caller keeps in a store of its
	// own, such as a local packahead Log. A Volume that keeps liveness lands
	// its child list and holders without storing the bytes, so it holds the
	// block as it holds an evicted one: a read of the bytes misses, and a later
	// put without External stores them. A store that keeps no liveness stores
	// the bytes as for any entry, which loses nothing.
	External bool
	// CacheFill marks a copy of a block read from another store, as
	// PutOpts.CacheFill does. A Volume that keeps liveness lands a batch of
	// fills under the bucket's leased fill roots.
	CacheFill bool
	// Kind is the kind the block's type declares, zero for none. A store that
	// keeps the entry in memory, such as PendingStore, keeps it with the entry.
	Kind BlockKind
	// PeerHeld declares that the writer will not store a child in Refs that
	// the store lacks: other devices wrote it, and a read fetches it from
	// them. A Volume that keeps liveness records such a child as held by
	// peers, which leaves the settle's front unchanged so the flip does not
	// wait for it, instead of as pending, which holds the flip until a put
	// stores it. The writer stores every child it wrote itself before, or in
	// the same batch as, the entry, since the collector may free what lies
	// below a child held by peers. The first naming of a child decides its
	// record, so no writer on the device may owe a block the entry declares: one
	// that writes the same block later stores it before it relies on it.
	// A store that keeps no liveness, or forwards the entry over RPC, drops
	// it, which lands the child pending.
	PeerHeld bool
	// carried is the decoded form of the block, which a store that keeps the
	// entry in memory serves with its bytes. Any other store ignores it.
	carried *carriedBlock
	// sealed marks an entry borrowed from a BufferedStore: Ref names Data, and
	// nothing changes Data, Refs or HeldRefs anymore. Another store may keep
	// them without a copy and need not hash Data again.
	sealed bool
}

// PutOpts returns options that put e alone as a batch put of e does: its ref
// and copies of both ref sets, with what e declares of them. A store that
// writes a batch one PutBlock at a time builds its options here, so none
// declares the refs complete without the held-only ones. PutOpts cannot say
// External or PeerHeld, and leaves CacheFill to a caller whose store keeps
// fills apart.
func (e *PutBatchEntry) PutOpts() *PutOpts {
	var ref *BlockRef
	if e.Ref != nil {
		ref = e.Ref.Clone()
	}
	return &PutOpts{
		ForceBlockRef: ref,
		Refs:          CloneBlockRefs(e.Refs),
		HeldRefs:      CloneBlockRefs(e.HeldRefs),
		RefsKnown:     e.RefsKnown,
	}
}
