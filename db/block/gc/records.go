package block_gc

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"hash/fnv"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/net/hash"
)

// Record kinds. Each kind byte begins a key under the Volume's liveness prefix.
// The child list keeps the kind and encoding of store format 6, so a format 6
// Volume carries its lists to format 7 in place. Format 10 adds the up and down
// logs and moves the pop mark, in lower case outside the old reference graph's
// kinds, which a Volume upgraded from a format before 7 deletes in the
// background. Format9Kinds lists the kinds it no longer writes. Format 11 keeps
// a leased root's expiry on its lease, in the free kinds 'e' and 'o', in place
// of format 10's index by expiry, 'E'.
const (
	// kindChildren keys the child list of a block by the block. Its value
	// packs the block keys of its children, sorted and distinct. The record
	// exists from the put that stored the block until the collector frees
	// it, so its presence is what "stored" means here. A list written from
	// the block's content, by Land, a refill or the settle walk, begins
	// with listMark. An unmarked list or one with an earlier verifier's mark
	// may lack a child, as Generation_GENERATION_OPEN describes. A block key never
	// begins with a zero byte, so the two cannot be confused.
	kindChildren byte = 'c'
	// kindCount keys the count record of a block by the block. A block with
	// no record has one holder, and a uvarint value n above zero gives it
	// n+1. A stored block at zero holders keeps a zero record instead: a zero
	// byte, then the big-endian ripe sequence, the up log's end when it last
	// reached zero, as Collector describes. A uvarint above zero never begins
	// with a zero byte, so the two cannot be confused, and only a block with a
	// child list has a zero record.
	kindCount byte = 'H'
	// kindRoot keys a named root by its bucket and name. Its value is a
	// RootEntry.
	kindRoot byte = 'R'
	// kindUpLog keys a page of the up log by its big-endian up sequence. Its
	// value packs the block keys of the blocks that gained a holder beyond
	// the one a stored block implies, once per holder, in no order. The
	// collector nets each page whatever its age, from the up cursor on.
	kindUpLog byte = 'u'
	// kindDownLog keys a page of the down log by its big-endian down
	// sequence. Its value is its big-endian commit time in Unix
	// milliseconds, then the packed block keys of the blocks that lost a
	// holder, once per holder. The collector nets the pages in sequence
	// order, each once it is Grace old and only in a slice that drained the
	// up log, so a down never nets before an up written before it, and the
	// first page left is the down log's cursor.
	kindDownLog byte = 'd'
	// kindQueue keys a block at zero holders by its big-endian ripe
	// sequence, then the block. It holds no value. The free walks it in
	// ripe order, stopping at the first entry the up cursor has not
	// reached, and a Land that references a queued block deletes its entry,
	// as Land describes.
	kindQueue byte = 'Q'
	// kindProof keys the completion proof of a block by the block: the graph
	// under it is stored. It holds no value and goes with the block.
	kindProof byte = 'P'
	// kindState is the one LivenessState record.
	kindState byte = 'S'
	// kindLogHeads is the one LogHeads record, present only while the
	// state's log_heads is set. Land rewrites it on each put that logs, so it
	// stays out of the state record that every upkeep slice reads.
	kindLogHeads byte = 'q'
	// kindLease keys a lease by its ID. Its value is the lease's big-endian
	// expiry in Unix milliseconds, zero once the collector released it, as
	// leases.go describes.
	kindLease byte = 'e'
	// kindLeaseRoot keys a root a lease holds by the ID's length as a
	// uvarint, the ID, then the root's bucket and name as namedKey writes
	// them. It holds no value, and SetRoot and DeleteRoot keep it with the
	// root.
	kindLeaseRoot byte = 'o'
	// kindHole keys a hole the audit found under a live root, by the block:
	// a block the store lost together with its child list, whose parents'
	// lists still reference it. Its value is empty, or holeWrittenOff once
	// an operator wrote the hole off, as Records.writeOffHole describes.
	// Its children's counts may lack its holder: no recount reads a list
	// for it, and an audit cannot tell whether the last one ran before the
	// loss. A put of the block counts it as stored, as Land describes,
	// gives its children its holder, and deletes the record, written off
	// or not. When the counts held it already, they stay one high until a
	// recount.
	kindHole byte = 'O'
	// kindParked keys a Dead block the free held back while the generation
	// is Open, by its big-endian ripe sequence, then the block, as the free
	// queue keys it, when its list still holds its children, as a collector
	// with ParkKeepsHolds parks. It holds no value. A parked block is in the
	// run, as Records.park describes. Once the generation leaves Open the
	// collector moves each back onto the free queue, where the free drops it
	// as unmarked and the sweep deletes it, giving its children their downs.
	kindParked byte = 'X'
	// kindReleased keys a parked block as kindParked does, when its park
	// released the holds its list gave, as the free does: its children have
	// their downs, so its list holds nothing while the key stands. It holds
	// no value. It is the one record of that fact, and every path that gives
	// the block's list a down or an up reads it: an unpark or a put gives the
	// ups back, and the sweep or a rebirth deletes the key and gives no down.
	// The collector never requeues it, since the sweep deletes the block.
	kindReleased byte = 'x'
	// kindFront keys a block on the settle's front, by the block: a block
	// with no list from content, stored or absent, referenced by a young or
	// verified block, a root or a down page not netted yet, which the walk
	// still has to decode. Every push writes it with no value, and the
	// reference scan sets its token on an entry it may pop, so a push
	// since the mark shows, as unrefScan describes. Land and the walk push
	// onto it while the generation is Open, as Generation_GENERATION_OPEN
	// describes. A write that marks the block's list takes its entry off,
	// and so does the collector once its free proof holds for the block. An
	// entry whose block the store does not list stays while it has holders
	// or its bytes remain, for the walk to list it. With neither the proof
	// pops it, and the reference scan pops one left at its implied holder
	// that no root or holding list references. A written-off hole is never on it, as Records.writeOffHole
	// describes.
	kindFront byte = 'G'
	// kindUnmarked keys an entry of the unmarked run, by the block: a block
	// whose bytes or list the store holds without a list from content, or
	// one the free parked while Open, as Records.park describes. Its value
	// is empty, runReborn once a put stored the block again, or runSwept
	// once the sweep deleted it. The run is built in slices while the
	// generation is Open, and is complete once its runComplete entry
	// holds listMark for this verifier. The flip makes each empty entry unmarked. While Sweeping no
	// entry is deleted, so the run stays the run at the flip until it
	// settles, as Generation_GENERATION_SWEEPING describes.
	kindUnmarked byte = 'I'
	// kindUnmarkedCount keys the count record of an unmarked block by the
	// block, in kindCount's encoding, while the generation is Sweeping. The
	// flip freezes an unmarked block's kindCount record. Every holder the
	// block gains or loses after the flip lands here instead, as
	// Records.countKind routes it. A block without one has its implied
	// holder alone, as at its birth. When the block leaves the run, by the
	// sweep or a rebirth, Records.releaseOld moves the record over the
	// frozen one.
	kindUnmarkedCount byte = 'T'
	// kindAdoptBorn keys a block Land gave birth to while the Volume adopts,
	// by the block. It holds no value and lasts until the adoption ends.
	kindAdoptBorn byte = 'B'
	// kindAdoptRoot keys a root Land moved while the Volume adopts, by its
	// bucket and name. Its value is the block key the name held when the
	// adoption began, empty when the name was free, and it lasts until the
	// adoption ends.
	kindAdoptRoot byte = 'A'
	// kindReleasePage keys a page of the child list of the freed block whose
	// paged release is in progress, by its big-endian page number. Its value
	// packs up to releasePageChildren block keys, as a child list does. The
	// pages exist from the free that starts the release until the slice that
	// moves their last child.
	kindReleasePage byte = 'D'
	// kindRevivePage keys a page of the child list of an unparked block whose
	// paged revive is in progress, by its big-endian number in the queue
	// LivenessState.ReviveNext and ReviveEnd bound. Its value packs the
	// children whose ups are not logged yet, as a child list does, at most
	// releasePageChildren. A page exists from the unpark that appends it
	// until the netting slice that logs its last up.
	kindRevivePage byte = 'b'
	// kindRewritten is one record, with no key past the kind and no value,
	// that a list rebuild or a Land writes when a list gains a child on a
	// Volume that keeps logs and no adoption counts: it logs no holder for
	// the child, so the counts lack those holders until an adoption
	// recounts the lists. The settle's
	// flip returns the Volume to unadopted when it finds it, and the adoption
	// that follows deletes it with the counts.
	kindRewritten byte = 'Y'
	// kindPopMark is one record, with no key past the kind, whose value is
	// the big-endian latest ripe sequence of a block the settle's front
	// popped while Open. A block at zero that references a popped child
	// reached zero no later than the child, so the flip waits only for the
	// queued blocks at or below the mark, as Collector.flip describes. A
	// readoption after a pop gives such a block a new ripe sequence, so it
	// raises the mark to the largest uint64 while it recounts and caps it
	// at the up log's end once the recount is done, past every ripe
	// sequence the recount gave, as Adopt describes. The flip deletes it.
	kindPopMark byte = 'k'
	// kindAddRev is one record, with no key past the kind, whose value is
	// the big-endian add revision: every transaction that writes a front
	// or hole key raises it once, through Records.addFront,
	// Records.addHole or Records.writeOffHole, the only writers of either
	// kind. A reader that found no front key, and no hole key but a
	// written-off one, in a read snapshot at revision n knows a later
	// transaction that reads n finds the same, from that one point read,
	// without seeking the prefixes over their deleted keys, as flipProof
	// describes. An absent record is revision zero.
	kindAddRev byte = 'v'
	// kindHolesClear is one record, with no key past the kind and no
	// value, present only while no hole key exists. Each collector pass
	// checks it, even before adoption or with frees off. The collector
	// writes it when a snapshot found no hole and the add revision still
	// matches. Records.addHole deletes it, so
	// Land checks a new block for a hole record only while it is absent,
	// as Records.holesOpen describes. An absent record claims nothing.
	// Not 'h', which the old reference graph used and its sweep deletes.
	kindHolesClear byte = 'z'
	// kindHeld keys the held-only children of a block by the block, written
	// only on format 13 stores when a block's list carries listMarkHeld. Its
	// value packs the sorted, distinct held-only block keys, a subset of the
	// union stored in kindChildren.
	kindHeld byte = 'j'
	// kindPending keys an absent walk child declared pending by a parent-first
	// writer on a format 13 store, by the child block. Its value is the
	// big-endian process open epoch that declared it.
	kindPending byte = 't'
	// kindForeign keys an absent held-only child never born on this Volume on
	// a format 13 store, by the child block. It holds no value and is revoked
	// on birth, a walk edge, or when its last namer releases it.
	kindForeign byte = '1'
	// kindPeer keys an absent walk child declared peer-held by a fill or
	// read-through writer on a format 13 store, by the child block. Its value
	// is empty while peer-held, or peerMissing once every peer answered
	// not-found.
	kindPeer byte = '2'
	// kindHoleNamer keys a marked list P that names a hole or pending child H
	// on a format 13 store, by H followed by P. It holds no value. Keeping
	// namers under their own kind avoids any prefix collision with kindHole.
	kindHoleNamer byte = '3'
	// kindOrphansClear is one record, with no key past the kind and no value,
	// written once Collector.sweepOrphans completes a full scan of raw stored
	// blocks on a Settled Volume with no remaining unreferenced listless
	// blocks. Reopen and flip delete it so a reopened Volume rescans after it
	// settles again.
	kindOrphansClear byte = '4'
)

// ListVerifierRevision identifies the verifier whose list and walk certificates
// the settle trusts. Raise it whenever exact decoding, type resolution or list
// verification changes in a way that can invalidate an earlier certificate.
// Walkers that persist finished visits must include it in their record keys.
const ListVerifierRevision = 2

// listMark begins a list certified by this verifier.
// The two zero bytes distinguish it from a legacy mark followed by block keys.
var listMark = []byte{0, 0, ListVerifierRevision}

// listMarkHeld begins a list certified by this verifier on a format 13 store
// that also carries at least one held-only child in kindHeld.
var listMarkHeld = []byte{0, 0, ListVerifierRevision, 'h'}

// flipMark certifies the writer that atomically flipped a proved generation.
// A run-completion mark alone is insufficient: older writers can accept it
// without replacing it, just as they preserve unknown state fields.
// Reopen replaces this mark; Settled retains it to authorize ordinary frees.
var flipMark = []byte{0, 0, ListVerifierRevision, 'f'}

// The unmarked run's values, and the key of its completion entry.
var (
	// runReborn is the value of a run entry whose block a put stored again
	// after the flip, so the block is live, and the sweep of an unmarked
	// parent skips it, since the put took back what the old list held.
	runReborn = []byte{'r'}
	// runSwept is the value of a run entry whose block the sweep deleted.
	// The entry stays until the run settles, so a child the block's old
	// list referenced still reads as inside the run at the flip, and a put
	// of the block after the sweep is a birth, not a rebirth.
	runSwept = []byte{'s'}
	// runComplete is the key after the kind of the entry that says the run
	// contains every block the store holds without a list from content. The
	// flip replaces listMark with flipMark and retains it through Settled.
	// A block key is never empty, so no block's entry has this key.
	runComplete = []byte{}
)

// format9PopMark is the key, after the prefix, of format 9's pop mark, which
// shared its kind with the old reference graph's 'p' records, so the sweep
// of that graph could delete it. Format 10 keeps it under kindPopMark.
const format9PopMark byte = 'p'

// format10Lease is the kind of format 10's lease index, which keyed each
// leased root by its expiry and then its bucket and name. Format 11 keeps the
// expiry on the root's lease instead, and CarryFormat10Leases moves the roots
// onto leases.
const format10Lease byte = 'E'

// CarryFormat9Counts rewrites up to limit of the zero records format 9 wrote
// among the count and frozen count records, after the position after (the kind
// byte and block key of the last record a call read, nil for the first), into
// format 10's encoding, and returns the last position it read and whether more
// may follow. Format 9 wrote the ripe sequence of a zero record as a uvarint,
// format 10 as eight big-endian bytes. A record already nine bytes long is
// format 10's, since a format 9 ripe sequence is far below the 2^49 a nine-byte
// uvarint encoding needs, so a rerun rewrites nothing twice. Every other
// record, holders beyond the implied one, keeps its encoding. It changes no
// count and no ripe sequence, so a parked block's parked key and a queued
// block's queue entry still match it.
func (r *Records) CarryFormat9Counts(ctx context.Context, after []byte, limit int) ([]byte, bool, error) {
	// Gather the format 9 zero records of both count kinds, to limit.
	type carry struct{ key, value []byte }
	var carries []carry
	n := 0
	for _, kind := range []byte{kindCount, kindUnmarkedCount} {
		// Skip a kind the position passed, and resume in the one the
		// position selects.
		var from []byte
		switch {
		case after != nil && after[0] > kind:
			continue
		case after != nil && after[0] == kind:
			from = append(bytes.Clone(after[1:]), 0)
		}

		// Gather the format 9 zero records of the kind.
		prefix := r.key(kind)
		err := r.scan(ctx, prefix, from, func(key []byte, value func() ([]byte, error)) (bool, error) {
			// Stop at the limit, and note the position read.
			if n == limit {
				return false, nil
			}
			n++
			after = append([]byte{kind}, key...)

			// Skip a nonzero record and one already in format 10's encoding.
			v, err := value()
			if err != nil || len(v) == 0 || v[0] != 0 || len(v) == 9 {
				return true, err
			}

			// Encode the ripe sequence as eight big-endian bytes.
			ripe, size := binary.Uvarint(v[1:])
			if size <= 0 || 1+size != len(v) {
				return false, errCountMalformed
			}
			carries = append(carries, carry{
				key:   append(bytes.Clone(prefix), key...),
				value: binary.BigEndian.AppendUint64([]byte{0}, ripe),
			})
			return true, nil
		})
		if err != nil {
			return after, false, err
		}
		if n == limit {
			break
		}
	}

	// Write them once the scan is closed.
	for _, c := range carries {
		if err := r.tx.Set(ctx, c.key, c.value); err != nil {
			return after, false, err
		}
	}
	return after, n == limit, nil
}

// CarryFormat9PopMark moves format 9's pop mark, when it exists, to the key
// format 10 keeps it under, reading one key and writing two.
func (r *Records) CarryFormat9PopMark(ctx context.Context) error {
	// Read the format 9 mark.
	old := r.key(format9PopMark)
	value, found, err := r.tx.Get(ctx, old)
	if err != nil || !found {
		return err
	}
	if err := r.tx.Set(ctx, r.key(kindPopMark), value); err != nil {
		return err
	}
	return r.tx.Delete(ctx, old)
}

// The kinds a copy of a Volume's liveness records reads.
const (
	// ChildrenRecordKind begins the key of a child list.
	ChildrenRecordKind = kindChildren
	// RootRecordKind begins the key of a named root.
	RootRecordKind = kindRoot
	// ProofRecordKind begins the key of a completion proof.
	ProofRecordKind = kindProof
)

// BlockKey returns the key encoding of ref: its hash type byte, never zero,
// and its digest, whose length the type fixes. An empty ref has none.
func BlockKey(ref *block.BlockRef) []byte {
	if ref.GetEmpty() {
		return nil
	}
	return AppendBlockKey(make([]byte, 0, blockKeyLen(ref)), ref)
}

// blockKeyLen returns the length of the BlockKey of a non-empty ref.
func blockKeyLen(ref *block.BlockRef) int {
	return 1 + len(ref.GetHash().GetHash())
}

// AppendBlockKey appends the BlockKey of a non-empty ref to dst, so a caller
// building many keys can share one allocation.
func AppendBlockKey(dst []byte, ref *block.BlockRef) []byte {
	h := ref.GetHash()
	dst = append(dst, byte(h.GetHashType())) //nolint:gosec // hash types fit in a byte.
	return append(dst, h.GetHash()...)
}

// ParseBlockKey returns the ref a BlockKey encodes and the bytes after it.
func ParseBlockKey(key []byte) (*block.BlockRef, []byte, error) {
	// Read a known hash type followed by a digest of its length.
	bkey, ok := nextBlockKey(key)
	if !ok {
		return nil, nil, errBadBlockKey
	}
	digest := bytes.Clone(bkey[1:])
	return block.NewBlockRef(&hash.Hash{HashType: hash.HashType(bkey[0]), Hash: digest}), key[len(bkey):], nil
}

// errBadBlockKey reports a record naming a block in an unknown encoding.
var errBadBlockKey = errors.New("liveness record names a block in an unknown encoding")

// Records reads and writes the liveness records of one Volume transaction:
// the child lists, count records and named roots that decide which blocks
// are live, and the up and down logs, free queue, proofs and state the
// collector keeps. Every key begins with prefix. Opening Records reads nothing.
type Records struct {
	// tx is the Volume transaction.
	tx kvtx.TxOps
	// prefix begins every liveness key.
	prefix []byte
	// unadopted reports that a write in the transaction returned the Volume
	// to unadopted.
	unadopted bool
	// pushedUnborn reports that a write in the transaction pushed onto the
	// front a block without a list at one holder.
	pushedUnborn bool
	// pushedFront reports that a write in the transaction pushed onto the
	// front via addFront.
	pushedFront bool
	// demotedHeld reports that a write in the transaction demoted an edge into
	// format 13 kindHeld or cleared a front scan token on a held-only child.
	demotedHeld bool
	// genKnown reports that gen holds the Volume's generation as the
	// transaction sees it, read from the state, written with it, or told by
	// AssumeSettled.
	genKnown bool
	// gen is the generation when genKnown is set.
	gen Generation
	// moved reports that a write in the transaction moved the generation.
	moved bool
	// queued are the queue entries the transaction wrote through enqueue, in
	// the order written, which the collector reads once it commits, as
	// Collector.queueFrom describes.
	queued []queuedBlock
	// addRaised reports that the transaction raised the add revision, so a
	// later front or hole key it writes raises it no further.
	addRaised bool
	// recount reports that a list a write gains a child in, and a released
	// park's unpark, owe a recount instead of logging the children's ups,
	// as RecountOnRewrite describes.
	recount bool
	// heldFormat reports that the Volume is stamped at store format 13,
	// enabling held-only sidecars, Foreign/peer-held/pending records, the
	// hole namer index, and single-transaction write-off. Format 12 stores
	// leave this false and run the format 12 paths unchanged.
	heldFormat bool
}

// SetHeldFormat enables format 13 record handling on r when enabled is true.
func (r *Records) SetHeldFormat(enabled bool) {
	r.heldFormat = enabled
}

// HeldFormat reports whether r runs format 13 record paths.
func (r *Records) HeldFormat() bool {
	return r.heldFormat
}

// RecountOnRewrite makes the transaction's list rewrites and released
// unparks owe a recount, as the collector did before they logged their
// children's ups: a rewrite of an adopted Volume's list that gains a child
// records that the counts owe a recount, and so does the unpark of a
// released park, so the flip returns the Volume to unadopted and an
// adoption counts every list again. No unpark then revives inline or
// through revive pages. It is the rollback switch that
// store_kvtx.Config.CollectorRecountOnRewrite sets.
func (r *Records) RecountOnRewrite() {
	r.recount = true
}

// AssumeSettled tells the records that the Volume's generation is
// Settled, which the Volume knows from a transaction that read or wrote it,
// so the transaction reads no state to learn it. Only a transaction that
// writes the state moves the generation, and it reads the state first, so
// a Volume that clears its knowledge before such a write commits never
// assumes a stale generation, as GenerationMoved describes.
func (r *Records) AssumeSettled() {
	r.genKnown, r.gen = true, Generation_GENERATION_SETTLED
}

// GenerationMoved reports whether a write in the transaction moved the
// Volume's generation: the settle's flip and its last step, or a reopen, as
// Land describes. A Volume that caches the generation drops the cache
// before such a transaction commits.
func (r *Records) GenerationMoved() bool {
	return r.moved
}

// Settled reports whether the transaction has seen the Volume's generation
// at Settled, read from the state or written with it.
func (r *Records) Settled() bool {
	return r.genKnown && r.gen == Generation_GENERATION_SETTLED
}

// generation returns the Volume's generation, reading the state unless the
// transaction knows it.
func (r *Records) generation(ctx context.Context) (Generation, error) {
	if !r.genKnown {
		if _, err := r.GetState(ctx); err != nil {
			return 0, err
		}
	}
	return r.gen, nil
}

// NewRecords returns the liveness records under prefix in tx.
func NewRecords(tx kvtx.TxOps, prefix []byte) *Records {
	return &Records{tx: tx, prefix: prefix}
}

// unadopt returns the Volume in state to unadopted under no run, as a claim
// does, ending any release in progress, and notes it for Unadopted. A
// revive in progress stays for the adoption's clear, as clearRevivePages
// describes. The caller writes state.
func (r *Records) unadopt(state *LivenessState) {
	// End any run and release, dropping the run's cursor.
	state.Adoption = Adoption_ADOPTION_UNADOPTED
	state.AdoptionRun = ""
	state.AdoptCursor = nil
	state.Release = nil
	r.unadopted = true
}

// Unadopted reports whether a write in the transaction returned the Volume to
// unadopted, so once it commits the owner of the Volume's adoption starts the
// recount.
func (r *Records) Unadopted() bool {
	return r.unadopted
}

// PushedUnborn reports whether a write in the transaction pushed onto the
// front a block without a child list that reads one holder, which may be an
// unborn block nothing references. Once it commits, the owner of the
// Volume's collector tells it with Collector.NoteUnbornPush, since no
// netting event follows such a push.
func (r *Records) PushedUnborn() bool {
	return r.pushedUnborn
}

// PushedFront reports whether a write in the transaction added or refreshed a
// settle front entry via addFront, so the Volume's online front prover knows
// to wake from idle.
func (r *Records) PushedFront() bool {
	return r.pushedFront
}

// DemotedHeld reports whether a write in the transaction demoted a held-only
// edge into format 13 kindHeld or cleared a front scan token on an absent
// held-only child, so the collector knows to invalidate cached walk findings
// and re-scan the front.
func (r *Records) DemotedHeld() bool {
	return r.demotedHeld
}

// key returns prefix, kind and the parts concatenated.
func (r *Records) key(kind byte, parts ...[]byte) []byte {
	// Size the key.
	size := len(r.prefix) + 1
	for _, p := range parts {
		size += len(p)
	}

	// Append the prefix, the kind and the parts.
	key := make([]byte, 0, size)
	key = append(key, r.prefix...)
	key = append(key, kind)
	for _, p := range parts {
		key = append(key, p...)
	}
	return key
}

// GetChildren returns the children in the child list of ref and whether the
// list exists, which is whether the Volume stores ref.
func (r *Records) GetChildren(ctx context.Context, ref *block.BlockRef) ([]*block.BlockRef, bool, error) {
	value, found, err := r.tx.Get(ctx, r.key(kindChildren, BlockKey(ref)))
	if err != nil || !found {
		return nil, found, err
	}
	children, err := DecodeChildren(value)
	return children, true, err
}

// ChildListKey returns the kvtx key holding the child list of ref.
func (r *Records) ChildListKey(ref *block.BlockRef) []byte {
	return r.key(kindChildren, BlockKey(ref))
}

// DecodeChildList decodes a raw kindChildren record value into its child refs
// and RefsSource, matching GetChildList.
func DecodeChildList(value []byte) ([]*block.BlockRef, block.RefsSource, error) {
	children, err := DecodeChildren(value)
	if err != nil {
		return nil, block.RefsUnknown, err
	}
	if listMarked(value) {
		return children, block.RefsAsserted, nil
	}
	return children, block.RefsListed, nil
}

// GetChildList returns the children in the child list of ref and what the
// list proves: RefsAsserted for a marked list, RefsListed for an unverified
// one, which may lack a child, and RefsUnknown when the Volume does not store
// ref.
func (r *Records) GetChildList(ctx context.Context, ref *block.BlockRef) ([]*block.BlockRef, block.RefsSource, error) {
	// Read the list, then say what its mark proves.
	value, found, err := r.tx.Get(ctx, r.ChildListKey(ref))
	if err != nil || !found {
		return nil, block.RefsUnknown, err
	}
	return DecodeChildList(value)
}

// HasChildren reports whether the child list of ref exists.
func (r *Records) HasChildren(ctx context.Context, ref *block.BlockRef) (bool, error) {
	return r.listed(ctx, BlockKey(ref))
}

// listed reports whether the child list of the block at key exists.
func (r *Records) listed(ctx context.Context, key []byte) (bool, error) {
	return r.tx.Exists(ctx, r.key(kindChildren, key))
}

// PutChildren writes the child list of ref from its content, with listMark.
func (r *Records) PutChildren(ctx context.Context, ref *block.BlockRef, children []*block.BlockRef) error {
	return r.tx.Set(ctx, r.key(kindChildren, BlockKey(ref)), packChildren(listMark, normalizeChildren(children)))
}

// markList returns the packed block keys as a list value written from
// content.
func markList(packed []byte) []byte {
	return append(bytes.Clone(listMark), packed...)
}

// listMarked reports whether this verifier certified the list value.
func listMarked(value []byte) bool {
	return bytes.HasPrefix(value, listMark)
}

// listKeys returns the packed block keys without a current or stale mark.
// A stale certificate loses authority, never the children it records.
func listKeys(value []byte) []byte {
	// Read the payload of a versioned mark, regardless of its revision.
	if len(value) >= 3 && value[0] == 0 && value[1] == 0 {
		if len(value) >= 4 && value[3] == 'h' {
			return value[4:]
		}
		return value[3:]
	}

	// A legacy mark has one zero byte before its block keys.
	if len(value) != 0 && value[0] == 0 {
		return value[1:]
	}
	return value
}

// listHasHeldMark reports whether value carries listMarkHeld for this verifier.
func listHasHeldMark(value []byte) bool {
	return bytes.HasPrefix(value, listMarkHeld)
}

// DeleteChildren deletes the child list of ref, which frees it in the liveness
// sense, and deletes its kindHeld sidecar on format 13 stores.
func (r *Records) DeleteChildren(ctx context.Context, ref *block.BlockRef) error {
	return r.deleteChildrenAndHeld(ctx, BlockKey(ref))
}

// ScanChildren calls fn with each child list in key order. The audit's release
// cursor depends on that order, so ScanChildren walks a sorted iterator rather
// than ScanPrefix, whose order a store such as Redis leaves undefined.
func (r *Records) ScanChildren(ctx context.Context, fn func(ref *block.BlockRef, children []*block.BlockRef) error) error {
	return r.scan(ctx, r.key(kindChildren), nil, func(key []byte, value func() ([]byte, error)) (bool, error) {
		// Decode the block and its list.
		ref, rest, err := ParseBlockKey(key)
		if err != nil || len(rest) != 0 {
			return false, errBadBlockKey
		}
		children, err := decodeValue(value)
		if err != nil {
			return false, err
		}
		return true, fn(ref, children)
	})
}

// scan calls fn with each record under prefix in key order, from the first
// key at or after prefix then from, until fn returns false or an error. fn
// gets the key after prefix and a reader of the value, so a scan that needs
// only keys reads no value. Both are valid only during the call.
func (r *Records) scan(ctx context.Context, prefix, from []byte, fn func(key []byte, value func() ([]byte, error)) (bool, error)) error {
	// Seek from, then walk the records under prefix, checking cancellation
	// periodically so long scans stop promptly on shutdown.
	it := r.tx.Iterate(ctx, prefix, true, false)
	defer it.Close()
	if err := it.Seek(append(bytes.Clone(prefix), from...)); err != nil {
		return err
	}
	var steps uint32
	for ; it.Valid(); it.Next() {
		if steps++; steps&0xff == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		more, err := fn(it.Key()[len(prefix):], it.Value)
		if err != nil || !more {
			return err
		}
	}
	return it.Err()
}

// decodeValue reads a value packing block keys, as a child list does, and
// decodes it.
func decodeValue(value func() ([]byte, error)) ([]*block.BlockRef, error) {
	v, err := value()
	if err != nil {
		return nil, err
	}
	return DecodeChildren(v)
}

// EncodeChildren packs the block keys of children, sorted and distinct, as a
// child list value.
func EncodeChildren(children []*block.BlockRef) []byte {
	return packChildren(nil, normalizeChildren(children))
}

// packChildren returns head followed by the keys of children, which
// normalizeChildren returned, in one allocation.
func packChildren(head []byte, children []*block.BlockRef) []byte {
	// Size the value, then append each key after head.
	size := len(head)
	for _, child := range children {
		size += blockKeyLen(child)
	}
	value := append(make([]byte, 0, size), head...)
	for _, child := range children {
		value = AppendBlockKey(value, child)
	}
	return value
}

// normalizeChildren returns the distinct, non-empty children in block key
// order, the list EncodeChildren stores, so a count of the list's holders
// matches the list.
func normalizeChildren(children []*block.BlockRef) []*block.BlockRef {
	// Drop the empty refs and sort by block key.
	out := make([]*block.BlockRef, 0, len(children))
	for _, child := range children {
		if !child.GetEmpty() {
			out = append(out, child)
		}
	}
	slices.SortFunc(out, compareRefs)

	// Drop the duplicates.
	return slices.CompactFunc(out, func(a, b *block.BlockRef) bool {
		return compareRefs(a, b) == 0
	})
}

// compareRefs orders a and b as their block keys, from their hash type and
// digest in place, without building either key.
func compareRefs(a, b *block.BlockRef) int {
	ha, hb := a.GetHash(), b.GetHash()
	if c := cmp.Compare(byte(ha.GetHashType()), byte(hb.GetHashType())); c != 0 { //nolint:gosec // hash types fit in a byte.
		return c
	}
	return bytes.Compare(ha.GetHash(), hb.GetHash())
}

// DecodeChildren decodes a child list value, marked or not, or packed block
// keys.
func DecodeChildren(value []byte) ([]*block.BlockRef, error) {
	var children []*block.BlockRef
	value = listKeys(value)
	for len(value) != 0 {
		child, rest, err := ParseBlockKey(value)
		if err != nil {
			return nil, err
		}
		children = append(children, child)
		value = rest
	}
	return children, nil
}

// GetHolders returns the netted holders of ref and, at zero holders, its
// ripe sequence: the cursor must pass it before the collector frees ref. An
// unmarked block's holders are the ones since the flip, as
// kindUnmarkedCount describes.
func (r *Records) GetHolders(ctx context.Context, ref *block.BlockRef) (holders, ripe uint64, err error) {
	return r.holders(ctx, BlockKey(ref))
}

// holders returns GetHolders of the block at key.
func (r *Records) holders(ctx context.Context, key []byte) (holders, ripe uint64, err error) {
	holders, ripe, _, err = r.countRecord(ctx, key)
	return holders, ripe, err
}

// countRecord returns holders as holders does, and whether the block has a
// count record. Without one, holders is the implied one, which a born block
// at one holder and a block the Volume never recorded share: only the
// block's bytes, list and hole records tell the two apart.
func (r *Records) countRecord(ctx context.Context, key []byte) (holders, ripe uint64, found bool, err error) {
	// Read the record of the kind the block's state picks.
	kind, err := r.countKind(ctx, key)
	if err != nil {
		return 0, 0, false, err
	}
	value, found, err := r.tx.Get(ctx, r.key(kind, key))
	if err != nil || !found {
		return 1, 0, false, err
	}
	holders, ripe, err = decodeHolders(value)
	return holders, ripe, true, err
}

// decodeHolders decodes a count record value as GetHolders returns it.
func decodeHolders(value []byte) (holders, ripe uint64, err error) {
	// A revocation count record holds 1 implied holder and its ripe sequence.
	if ripe, ok := decodeRevokeRecord(value); ok {
		return 1, ripe, nil
	}

	// A zero record holds the ripe sequence after its zero byte.
	if len(value) != 0 && value[0] == 0 {
		if len(value) != 9 {
			return 0, 0, errCountMalformed
		}
		return 0, binary.BigEndian.Uint64(value[1:]), nil
	}

	// Any other holds the holders beyond the implied one.
	n, size := binary.Uvarint(value)
	if size <= 0 {
		return 0, 0, errCountMalformed
	}
	return n + 1, 0, nil
}

// revokeRecord returns the 10-byte count record value of an unlisted format 13
// block floored at 1 implied holder with a revocation queued at ripe.
func revokeRecord(ripe uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{0, 1}, ripe)
}

// decodeRevokeRecord reports whether value is a 10-byte revocation count
// record and returns its ripe sequence.
func decodeRevokeRecord(value []byte) (uint64, bool) {
	if len(value) == 10 && value[0] == 0 && value[1] == 1 {
		return binary.BigEndian.Uint64(value[2:]), true
	}
	return 0, false
}

// errCountMalformed reports a count record that decodes to nothing.
var errCountMalformed = errors.New("liveness count record is malformed")

// parseCount decodes the holders a count record of the plain uvarint
// encoding holds.
func parseCount(value []byte) (uint64, error) {
	n, size := binary.Uvarint(value)
	if size <= 0 {
		return 0, errCountMalformed
	}
	return n, nil
}

// SetHolders writes the count record of ref with holders, deleting it at one,
// the implied holder, and writing a zero record with ripe at none. Only a
// block with a child list may be set to zero. An unmarked block's record is
// its kindUnmarkedCount record.
func (r *Records) SetHolders(ctx context.Context, ref *block.BlockRef, holders, ripe uint64) error {
	// Write the record of the kind the block's state picks.
	bkey := BlockKey(ref)
	kind, err := r.countKind(ctx, bkey)
	if err != nil {
		return err
	}
	key := r.key(kind, bkey)
	switch holders {
	case 0:
		return r.tx.Set(ctx, key, zeroRecord(ripe))
	case 1:
		return r.tx.Delete(ctx, key)
	}
	return r.tx.Set(ctx, key, binary.AppendUvarint(nil, holders-1))
}

// zeroRecord returns the count record value of a block at zero holders,
// ripe at ripe.
func zeroRecord(ripe uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{0}, ripe)
}

// Present reports whether the Volume stores ref in the liveness sense: it
// has a child list and does not read absent, as Hidden describes. A reader
// treats a block that is not present as absent, and a Land refuses a hold
// onto one, so the writer puts it again.
func (r *Records) Present(ctx context.Context, ref *block.BlockRef) (bool, error) {
	listed, err := r.HasChildren(ctx, ref)
	if err != nil || !listed {
		return false, err
	}
	hidden, err := r.Hidden(ctx, ref)
	return !hidden, err
}

// Hidden reports whether ref, a block with a child list, reads absent until a
// put stores it again: while Sweeping, an unmarked block, whose put gives birth
// to it again, as Records.rebirth describes, including every block parked at
// the flip, since the park put the block in the run. While Open, a parked
// block, which the walk skips, so its list may lack a child the flip leaves in
// the run, and a hold onto it would revive that list over a child the sweep
// deletes. While Settled, Hidden reads only the generation. While Sweeping,
// Hidden reads one run entry. While Open, Hidden reads the count record and,
// for a zero record, its parked key.
func (r *Records) Hidden(ctx context.Context, ref *block.BlockRef) (bool, error) {
	gen, err := r.generation(ctx)
	if err != nil {
		return false, err
	}
	switch gen {
	case Generation_GENERATION_OPEN:
		return r.parked(ctx, BlockKey(ref))
	case Generation_GENERATION_SWEEPING:
		return r.Unmarked(ctx, BlockKey(ref))
	}
	return false, nil
}

// parked reports whether the free parked the block at key: its count is a
// zero record whose ripe sequence names a parked or released key. Call it
// only while Open, when its count is the kindCount record and every parked
// key waits for the flip.
func (r *Records) parked(ctx context.Context, key []byte) (bool, error) {
	_, parked, released, err := r.parkState(ctx, key)
	return parked || released, err
}

// parkState reports whether the block at key, with a zero count record
// ripe at ripe, has a parked key and whether it has a released key. The
// flip freezes an unmarked block's kindCount record, so while Sweeping it
// finds the key the park wrote. It reads the count, and for a zero one up to
// two keys.
func (r *Records) parkState(ctx context.Context, key []byte) (ripe uint64, parked, released bool, err error) {
	// Read the count, then for a zero one its released and parked keys.
	value, found, err := r.tx.Get(ctx, r.key(kindCount, key))
	if err != nil || !found {
		return 0, false, false, err
	}
	holders, ripe, err := decodeHolders(value)
	if err != nil || holders != 0 {
		return 0, false, false, err
	}
	if released, err = r.tx.Exists(ctx, r.releasedKey(ripe, key)); err != nil || released {
		return ripe, false, released, err
	}
	parked, err = r.tx.Exists(ctx, r.parkedKey(ripe, key))
	return ripe, parked, false, err
}

// releasedLists returns the block keys of the lists a park while Open
// released: those of the blocks with a released key, whose children the park
// gave their downs, so the lists name children they no longer hold. It scans
// the released keys, one per such park, and keeps them in memory, so it
// suits an audit.
func (r *Records) releasedLists(ctx context.Context) (map[string]struct{}, error) {
	released := make(map[string]struct{})
	err := r.scan(ctx, r.key(kindReleased), nil, func(key []byte, _ func() ([]byte, error)) (bool, error) {
		if len(key) < 8 {
			return false, errBadBlockKey
		}
		released[string(key[8:])] = struct{}{}
		return true, nil
	})
	return released, err
}

// parkedAt reports whether the block at key, with a zero count ripe at
// ripe, has a parked or a released key. It reads up to two keys.
func (r *Records) parkedAt(ctx context.Context, key []byte, ripe uint64) (bool, error) {
	if released, err := r.tx.Exists(ctx, r.releasedKey(ripe, key)); err != nil || released {
		return released, err
	}
	return r.tx.Exists(ctx, r.parkedKey(ripe, key))
}

// releasedPark reports whether the block at key is a released park: its
// count is at zero and its park gave its children their downs, so its list
// holds nothing. It reads the count record, and at zero the released key.
func (r *Records) releasedPark(ctx context.Context, key []byte) (bool, error) {
	holders, ripe, err := r.holders(ctx, key)
	if err != nil || holders != 0 {
		return false, err
	}
	return r.tx.Exists(ctx, r.releasedKey(ripe, key))
}

// AnyParked reports whether the free parked any block that waits for the
// flip. It seeks the parked and released prefixes, so it steps over every
// deleted key at their start; its one caller reads it once as the Volume
// opens, in a read snapshot that holds no writer.
func (r *Records) AnyParked(ctx context.Context) (bool, error) {
	found, err := r.anyKey(ctx, r.key(kindParked))
	if err != nil || found {
		return found, err
	}
	return r.anyKey(ctx, r.key(kindReleased))
}

// park parks the Dead block at key, queued at the queue key queued, while
// Open: its queue entry turns into its parked key, parked, a kindParked key
// or, when the caller gives the children their downs in the same
// transaction, a kindReleased one, and it joins the run, so the flip unmarks
// it with the old blocks. The walk skips a parked
// block, so its list may lack a child the flip leaves in the run; a block
// that names such a child and stays present after the flip could be held
// again over a child the sweep deletes. An old block's run entry is
// already empty, or the run's scan writes it, so the write changes nothing
// there. It reads nothing.
func (r *Records) park(ctx context.Context, queued, parked, key []byte) error {
	if err := r.tx.Delete(ctx, queued); err != nil {
		return err
	}
	if err := r.tx.Set(ctx, parked, nil); err != nil {
		return err
	}
	return r.tx.Set(ctx, r.key(kindUnmarked, key), nil)
}

// unpark ends the park of the block at key, parked at ripe, when it gains a
// holder while Open, as an up gives it: its parked key goes, and so does its
// run entry when its list is marked, which only the park wrote. An old block's
// list stays unverified, so it stays in the run. A released park's list holds
// again once its key goes, and its children lack those holders, so the
// unpark revives it, as revive describes: inline, giving each child its up,
// and reporting the children it revived, which the caller charges against its
// budget of moves, or for a list longer than budget or one up page, through
// revive pages the netting logs the ups from. A released park without a list,
// which a repair deleted, and every released park under RecountOnRewrite,
// instead records under state that the counts owe a recount, which the flip
// runs before anything is deleted, and until which nothing is freed or
// parked. Land refuses a hold onto a parked block
// except in a partial batch, as a cache fill puts, so such a fill's up or an
// underflow reaches it: the free parks only up to the up cursor, so no up
// logged before the park nets after it. A released park's children the walk
// owes a decode return to the front, absent ones too, which is what lets the
// reference scan pop an absent child of a released list, as unrefScan
// describes: an inline revive pushes them here, and a paged one with each
// page. That push runs with the reference scan switched off too, where
// it only keeps an entry the front would have lacked. It reads the released
// key and the list record, and for an inline revive or a recount one list
// record per child, with a hole read for an unlisted one and a front key
// written for each child owed, all in the caller's transaction. A paged
// revive writes one page per releasePageChildren children instead.
func (r *Records) unpark(ctx context.Context, state *LivenessState, key []byte, ripe uint64, budget int) (int, error) {
	// Delete the park's keys, and read its list.
	released, err := r.tx.Exists(ctx, r.releasedKey(ripe, key))
	if err != nil {
		return 0, err
	}
	if released {
		if err := r.tx.Delete(ctx, r.releasedKey(ripe, key)); err != nil {
			return 0, err
		}
	}
	if err := r.tx.Delete(ctx, r.parkedKey(ripe, key)); err != nil {
		return 0, err
	}
	list, listed, err := r.tx.Get(ctx, r.key(kindChildren, key))
	if err != nil {
		return 0, err
	}

	// Give a released list's children their holders again, or owe a
	// recount for one without a list, which a repair deleted, or under the
	// rollback switch.
	revived, paged := 0, false
	if released {
		if listed && !r.recount {
			if revived, paged, err = r.revive(ctx, state, listKeys(list), min(budget, logPageKeys)); err != nil {
				return 0, err
			}
		} else if err := r.noteRewrite(ctx, state); err != nil {
			return 0, err
		}
	}
	if !listed {
		return revived, nil
	}

	// Leave the run when the list is marked.
	if listMarked(list) {
		if err := r.tx.Delete(ctx, r.key(kindUnmarked, key)); err != nil {
			return 0, err
		}
	}

	// Return a released list's owed children to the front, as unrunParked
	// does: the list holds them again, and the walk or the reference scan
	// may have popped one while the park left it unheld. A paged revive
	// pushes each page's with its ups.
	if !released || paged {
		return revived, nil
	}
	return revived, r.pushChildren(ctx, listKeys(list), nil)
}

// revive gives each child in the packed list children of the released park
// at key that an up unparks its holder again, as logUps describes, a parked
// child included. A list of at most limit children it revives inline,
// reporting how many. A longer one it pages: it appends the list to state's
// queue of revive pages, and reports paged, so the netting logs the ups a
// page at a time, as netting.continueRevive describes, and a netting
// transaction stays bounded.
//
// Its caller is the netting, which reports its slice full once it appended
// ups or started a paged revive, so the pass nets them before it frees, pops
// or flips: the flip never sees a parked child an un-netted up holds, and
// the child's up unparks it, which revives a released child in turn. While
// a paged revive is in progress nothing frees, pops or flips at all.
func (r *Records) revive(ctx context.Context, state *LivenessState, children []byte, limit int) (int, bool, error) {
	// Collect a list that fits, and page a longer one.
	var keys [][]byte
	if err := eachKey(children, func(child []byte) error {
		keys = append(keys, child)
		return nil
	}); err != nil {
		return 0, false, err
	}
	if len(keys) > limit {
		return 0, true, r.appendRevivePages(ctx, state, keys)
	}

	// Log each child's up.
	if _, err := r.logUps(ctx, state, keys, false); err != nil {
		return 0, false, err
	}
	return len(keys), false, nil
}

// logUps appends the ups of the block keys keys, each gaining one holder, to
// the up log while the generation is Open, advancing state, which the caller
// writes, and takes each one at zero off the free queue first, as
// dequeueZeros describes. With refuseParked set it writes nothing, and
// reports false, when a key is parked, since the flip does not wait on the
// up log: a parked block stays in the run, so the flip would unmark it while
// the up's list holds it.
func (r *Records) logUps(ctx context.Context, state *LivenessState, keys [][]byte, refuseParked bool) (bool, error) {
	ok, err := r.dequeueZeros(ctx, keys, refuseParked)
	if err != nil || !ok {
		return false, err
	}
	return true, r.appendLogs(ctx, state, time.Time{}, keys, nil)
}

// dequeueZeros takes each of the block keys keys whose count reads zero off
// the free queue, for a caller about to log each one's up. With
// refuseParked set it deletes nothing, and reports false, when a key is
// parked.
//
// Invariant: a block with an up logged and not netted is not queued, so the
// free cannot take it before the up nets. A key queued at zero leaves the
// queue here, and one a netting in the caller's transaction takes to zero
// after this ripens at the up log's end, past these ups. A parked key has a
// parked key in place of its queue entry.
//
// It reads one count record per key in one batch, and a parked and a
// released key per key at zero, and deletes one queue key per key at zero.
func (r *Records) dequeueZeros(ctx context.Context, keys [][]byte, refuseParked bool) (bool, error) {
	// Read each key's count record.
	if len(keys) == 0 {
		return true, nil
	}
	reads := make([][]byte, len(keys))
	for i, key := range keys {
		reads[i] = r.key(kindCount, key)
	}
	values, found, err := kvtx.GetBatch(ctx, r.tx, reads)
	if err != nil {
		return false, err
	}

	// Find the keys at zero or carrying a queued format 13 revocation, refusing
	// a parked one when asked.
	type zero struct {
		key        []byte
		ripe       uint64
		clearCount bool
	}
	var zeros []zero
	for i, key := range keys {
		if !found[i] {
			continue
		}
		if revRipe, ok := decodeRevokeRecord(values[i]); ok {
			zeros = append(zeros, zero{key: key, ripe: revRipe, clearCount: true})
			continue
		}
		holders, ripe, err := decodeHolders(values[i])
		if err != nil {
			return false, err
		}
		if holders != 0 {
			continue
		}
		if refuseParked {
			parked, err := r.parkedAt(ctx, key, ripe)
			if err != nil || parked {
				return false, err
			}
		}
		zeros = append(zeros, zero{key: key, ripe: ripe})
	}

	// Take each off the queue and cancel any format 13 revocation count record
	// so the block stays at its implied 1 holder until the logged up nets.
	for _, z := range zeros {
		if err := r.tx.Delete(ctx, r.queueKey(z.ripe, z.key)); err != nil {
			return false, err
		}
		if z.clearCount {
			if err := r.tx.Delete(ctx, r.key(kindCount, z.key)); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

// unrunParked takes each parked block of kind, kindParked or kindReleased, that
// page names and its transaction still reads, out of the run, as unpark does.
// The caller calls it only while the generation is Open. A readoption calls it
// before it deletes the parked records, and its recount then counts every
// stored list, a released one too. A released list holds its children again
// once counted, and the walk may have popped a child while the park left it at
// zero, so each child the walk owes a decode returns to the front, absent ones
// too: the count returns only stored children of marked lists. It reads the
// parked presence, stored child lists, and deduplicated released children in
// batches per page.
func (r *Records) unrunParked(ctx context.Context, kind byte, page *keyPage) error {
	// Validate the page keys and check which parked records still exist in one
	// batch.
	parkedKeys := make([][]byte, 0, len(page.ends))
	blockKeys := make([][]byte, 0, len(page.ends))
	err := page.each(func(parked []byte) error {
		if len(parked) < 8 {
			return errBadBlockKey
		}
		parkedKeys = append(parkedKeys, r.key(kind, parked))
		blockKeys = append(blockKeys, parked[8:])
		return nil
	})
	if err != nil || len(parkedKeys) == 0 {
		return err
	}
	exists, err := kvtx.ExistsBatch(ctx, r.tx, parkedKeys)
	if err != nil {
		return err
	}

	// Read the child lists of still-present parked blocks in one batch.
	presentKeys := blockKeys[:0]
	listKeysBatch := make([][]byte, 0, len(blockKeys))
	for i, ok := range exists {
		if !ok {
			continue
		}
		presentKeys = append(presentKeys, blockKeys[i])
		listKeysBatch = append(listKeysBatch, r.key(kindChildren, blockKeys[i]))
	}
	if len(listKeysBatch) == 0 {
		return nil
	}
	lists, listed, err := kvtx.GetBatch(ctx, r.tx, listKeysBatch)
	if err != nil {
		return err
	}

	// Take each marked one out of the run; an unverified one stays. Gather
	// unique children of released lists so pushOwedBatch resolves them once.
	var children [][]byte
	var seen map[string]struct{}
	if kind == kindReleased {
		seen = make(map[string]struct{})
	}
	for i, key := range presentKeys {
		if !listed[i] {
			continue
		}
		if listMarked(lists[i]) {
			if err := r.tx.Delete(ctx, r.key(kindUnmarked, key)); err != nil {
				return err
			}
		}
		if kind == kindReleased {
			for packed := listKeys(lists[i]); len(packed) != 0; {
				child, ok := nextBlockKey(packed)
				if !ok {
					return errBadBlockKey
				}
				packed = packed[len(child):]
				if _, dup := seen[string(child)]; dup {
					continue
				}
				seen[string(child)] = struct{}{}
				children = append(children, child)
			}
		}
	}
	_, err = r.pushOwedBatch(ctx, children)
	return err
}

// repark takes the parked block at key back from the free, while Open, so
// a put can give birth to it again: it deletes its zero count, which leaves
// it the implied holder of a born block, its parked key, its run entry and
// its front entry. A put of a block without a list left with a zero count
// reparks it in any generation; while Sweeping its run entry stays, since
// the run stays the run at the flip, and it is not unmarked. The caller
// writes its list from content and logs a holder for each child as for a
// born block. A park that kept its holds left the stored list holding its
// children, so it returns the block keys of that list, which lose this
// holder as a rebirth's released children do, and reports holds. A released
// park already gave them their downs, so it returns that list with holds
// false: the put's list gives the ups, and a copied put that keeps the stored
// list gives that list's.
func (r *Records) repark(ctx context.Context, state *LivenessState, key []byte) (children [][]byte, holds bool, err error) {
	// Read the ripe sequence that keys the parked entry, and whether the
	// park released the list's holds.
	value, _, err := r.tx.Get(ctx, r.key(kindCount, key))
	if err != nil {
		return nil, false, err
	}
	_, ripe, err := decodeHolders(value)
	if err != nil {
		return nil, false, err
	}
	released, err := r.tx.Exists(ctx, r.releasedKey(ripe, key))
	if err != nil {
		return nil, false, err
	}

	// Read the children of the stored list.
	list, _, err := r.tx.Get(ctx, r.key(kindChildren, key))
	if err != nil {
		return nil, false, err
	}
	for packed := listKeys(list); len(packed) != 0; {
		child, ok := nextBlockKey(packed)
		if !ok {
			return nil, false, errBadBlockKey
		}
		children = append(children, bytes.Clone(child))
		packed = packed[len(child):]
	}

	// Delete the count, the parked keys, the queue entry, the front entry
	// and, unless Sweeping, the run entry.
	for _, del := range [][]byte{
		r.key(kindCount, key), r.parkedKey(ripe, key), r.releasedKey(ripe, key),
		r.queueKey(ripe, key), r.key(kindFront, key),
	} {
		if err := r.tx.Delete(ctx, del); err != nil {
			return nil, false, err
		}
	}
	if state.GetGeneration() == Generation_GENERATION_SWEEPING {
		return children, !released, nil
	}
	return children, !released, r.tx.Delete(ctx, r.key(kindUnmarked, key))
}

// Held reports whether ref is present and nothing may free it: its count
// record is not a zero record, or it is a zero record off the free queue. A
// root renewed onto a block that is not held would hold a block the collector
// may free. A hidden block is not held: a Land refuses a hold onto it.
//
// Invariant: a present block at zero holders that is off the free queue at
// its ripe sequence carries an up the netting has not counted. A Land that
// holds a stored block at zero dequeues it in the same transaction that logs
// its up, as lander.dequeue describes, and the collector frees only a queued
// block. The netting queues it again only when its count returns to zero, at a
// ripe sequence no free passes before every up logged ahead of it nets, so a
// hold that reads it Held logs its own up in time. A parked or released block
// is off the queue too, but reads hidden while Open, and every unmarked block
// reads hidden while Sweeping. A zero record that damage left off the queue
// is never freed either, so reading it Held keeps data.
//
// Cost: one count record read, and one queue key read for a block at zero.
func (r *Records) Held(ctx context.Context, ref *block.BlockRef) (bool, error) {
	// Answer absent for a block that is not present.
	present, err := r.Present(ctx, ref)
	if err != nil || !present {
		return false, err
	}

	// Read whether its count holds it.
	key := BlockKey(ref)
	holders, ripe, err := r.holders(ctx, key)
	if err != nil || holders != 0 {
		return holders != 0, err
	}

	// At zero, read whether the collector may free it.
	queued, err := r.tx.Exists(ctx, r.queueKey(ripe, key))
	return !queued, err
}

// rootKey returns the key of the root named name in bucketID.
func (r *Records) rootKey(bucketID, name string) []byte {
	return r.namedKey(kindRoot, bucketID, name)
}

// namedKey returns the key of kind for the name in bucketID: the bucket's
// length as a uvarint, the bucket and the name.
func (r *Records) namedKey(kind byte, bucketID, name string) []byte {
	return r.key(kind, binary.AppendUvarint(nil, uint64(len(bucketID))), []byte(bucketID), []byte(name))
}

// ParseNamedKey splits the part of a namedKey after its kind into the bucket
// and the name.
func ParseNamedKey(rest []byte) (string, string, error) {
	// Bound the bucket slice before converting either component.
	n, size := binary.Uvarint(rest)
	if size <= 0 || uint64(len(rest)-size) < n { //nolint:gosec // size > 0 and at most len(rest).
		return "", "", errors.New("liveness root record is malformed")
	}
	return string(rest[size : size+int(n)]), string(rest[size+int(n):]), nil //nolint:gosec // n fits the key.
}

// heldRootEntry returns the entry of a root that holds the block at key.
func heldRootEntry(key []byte, lease string) *RootEntry {
	return &RootEntry{Target: &RootEntry_Held{Held: key}, Lease: lease}
}

// TargetKey returns the block key the entry names, held or attested. A name
// lookup reads it; a reader of holders reads GetHeld, which is nil for an
// attested entry, since an attested root holds nothing.
func (e *RootEntry) TargetKey() []byte {
	if key := e.GetHeld(); key != nil {
		return key
	}
	return e.GetAttested()
}

// GetRoot returns the entry of the root named name in bucketID, or nil when
// the name is free.
func (r *Records) GetRoot(ctx context.Context, bucketID, name string) (*RootEntry, error) {
	value, found, err := r.tx.Get(ctx, r.rootKey(bucketID, name))
	if err != nil || !found {
		return nil, err
	}
	entry := &RootEntry{}
	return entry, entry.UnmarshalVT(value)
}

// SetRoot writes the entry of the root named name in bucketID, and moves its
// lease index record to the entry's lease.
func (r *Records) SetRoot(ctx context.Context, bucketID, name string, entry *RootEntry) error {
	// Move the lease index record.
	if err := r.moveLeaseRoot(ctx, bucketID, name, entry.GetLease()); err != nil {
		return err
	}

	// Write the entry.
	value, err := entry.MarshalVT()
	if err != nil {
		return err
	}
	return r.tx.Set(ctx, r.rootKey(bucketID, name), value)
}

// DeleteRoot frees the root named name in bucketID, with its lease index
// record.
func (r *Records) DeleteRoot(ctx context.Context, bucketID, name string) error {
	if err := r.moveLeaseRoot(ctx, bucketID, name, ""); err != nil {
		return err
	}
	return r.tx.Delete(ctx, r.rootKey(bucketID, name))
}

// ListRoots calls fn with each root of bucketID whose name starts with
// prefix, in name order.
func (r *Records) ListRoots(ctx context.Context, bucketID, prefix string, fn func(name string, entry *RootEntry) error) error {
	return r.ListRootsAfter(ctx, bucketID, prefix, "", fn)
}

// ListRootsAfter calls fn with each root of bucketID whose name starts with
// prefix and sorts after the name after, in name order, until fn returns an
// error. An empty after lists from the first root. It seeks to the name, so a
// caller that lists a prefix in slices crosses none of the roots it already
// deleted, which a scan from the prefix's start walks one by one until the
// store checkpoints.
func (r *Records) ListRootsAfter(ctx context.Context, bucketID, prefix, after string, fn func(name string, entry *RootEntry) error) error {
	// Seek past after: the smallest key that follows its root's own.
	under := append(r.namedKey(kindRoot, bucketID, ""), prefix...)
	var from []byte
	if after != "" && bytes.HasPrefix([]byte(after), []byte(prefix)) {
		from = append([]byte(after[len(prefix):]), 0)
	} else if after > prefix {
		// Every name under prefix sorts before after.
		return nil
	}
	return r.scan(ctx, under, from, func(key []byte, value func() ([]byte, error)) (bool, error) {
		entry, err := decodeMsg[RootEntry](value)
		if err != nil {
			return false, err
		}
		return true, fn(prefix+string(key), entry)
	})
}

// decodeMsg reads a value and decodes it as a message of type T.
func decodeMsg[T any, P interface {
	*T
	UnmarshalVT([]byte) error
}](value func() ([]byte, error)) (P, error) {
	v, err := value()
	if err != nil {
		return nil, err
	}
	msg := P(new(T))
	return msg, msg.UnmarshalVT(v)
}

// ScanRoots calls fn with every named root of every bucket.
func (r *Records) ScanRoots(ctx context.Context, fn func(bucketID, name string, entry *RootEntry) error) error {
	prefix := r.key(kindRoot)
	return r.tx.ScanPrefix(ctx, prefix, func(key, value []byte) error {
		// Split the bucket from the name.
		bucketID, name, err := ParseNamedKey(key[len(prefix):])
		if err != nil {
			return err
		}

		// Decode the entry.
		entry := &RootEntry{}
		if err := entry.UnmarshalVT(value); err != nil {
			return err
		}
		return fn(bucketID, name, entry)
	})
}

// CertifyGeneration records this verifier's proof of the generation.
// The caller must prove the generation safe to sweep (or the Volume empty),
// and write its state in the same transaction. Reopen invalidates this proof.
func (r *Records) CertifyGeneration(ctx context.Context) error {
	return r.tx.Set(ctx, r.key(kindUnmarked, runComplete), flipMark)
}

// MarkOrphansClear writes kindOrphansClear for a freshly initialized empty
// Volume that contains no raw stored blocks to scan.
func (r *Records) MarkOrphansClear(ctx context.Context) error {
	return r.tx.Set(ctx, r.key(kindOrphansClear), nil)
}

// runIncomplete reports whether this verifier has not completed the run.
// An earlier verifier may have omitted lists its marks certified.
// It reads one key.
func (r *Records) runIncomplete(ctx context.Context) (bool, error) {
	value, _, err := r.tx.Get(ctx, r.key(kindUnmarked, runComplete))
	return !bytes.Equal(value, listMark) && !bytes.Equal(value, flipMark), err
}

// addFront pushes the block at key onto the front, raising the add
// revision, as kindAddRev describes. It is the one writer that adds a front
// key, and it writes no value, which deletes the mark a reference scan set
// on an entry already there. On format 13 it also clears kindForeign so a
// walk push never coexists with a Foreign record.
func (r *Records) addFront(ctx context.Context, key []byte) error {
	// Raise the add revision, clear any stale Foreign record on format 13,
	// and mark the transaction as having touched the settle front.
	if err := r.raiseAddRev(ctx); err != nil {
		return err
	}
	if r.heldFormat {
		if err := r.tx.Delete(ctx, r.key(kindForeign, key)); err != nil {
			return err
		}
	}
	r.pushedFront = true
	return r.tx.Set(ctx, r.key(kindFront, key), nil)
}

// addHole records the block at key as a hole, raising the add revision
// and deleting the holes-clear mark, as kindAddRev and kindHolesClear
// describe. It is the one writer that adds a hole key: writeOffHole
// rewrites the value of one that exists.
func (r *Records) addHole(ctx context.Context, key []byte) error {
	if err := r.raiseAddRev(ctx); err != nil {
		return err
	}
	if err := r.tx.Delete(ctx, r.key(kindHolesClear)); err != nil {
		return err
	}
	return r.tx.Set(ctx, r.key(kindHole, key), nil)
}

// raiseAddRev raises the add revision once per transaction. Cost: one point
// read and one write, in a transaction that writes a front or hole key.
func (r *Records) raiseAddRev(ctx context.Context) error {
	// Raise it once, however many keys the transaction adds.
	if r.addRaised {
		return nil
	}
	rev, err := r.addRev(ctx)
	if err != nil {
		return err
	}
	r.addRaised = true
	return r.tx.Set(ctx, r.key(kindAddRev), binary.BigEndian.AppendUint64(nil, rev+1))
}

// addRev reads the add revision. It reads one key.
func (r *Records) addRev(ctx context.Context) (uint64, error) {
	value, found, err := r.tx.Get(ctx, r.key(kindAddRev))
	if err != nil || !found {
		return 0, err
	}
	if len(value) != 8 {
		return 0, errors.New("liveness add revision is malformed")
	}
	return binary.BigEndian.Uint64(value), nil
}

// holeWrittenOff is the value of a hole key an operator wrote off.
var holeWrittenOff = []byte{'w'}

// holeRecovered is the value of a hole key written by RecoverPending after a
// crash left a pending child behind. It is not written off and holds the flip
// until a put stores the block or an operator writes it off.
var holeRecovered = []byte{'r'}

// peerMissing is the value of a kindPeer key once every peer answered
// not-found for the block. It does not hold the flip and can be promoted to a
// hole by an operator command.
var peerMissing = []byte{'m'}

// writeOffHole writes off the hole at key, and reports whether a hole
// record exists there. A hole written off already keeps its value.
//
// Rule: a write-off refuses with ErrHoleOwed a block the settle front
// holds or a marked list names: it may be a real child whose stored
// descendants only its list reaches. pushOwed puts each unmarked block a
// marked list names on the front, so the front key stands for the marked
// lists here, and WriteOffHoles scans them too before it writes.
//
// Invariant: a written-off hole has no front key, and pushOwed, the one
// push that reaches a block without a list, skips one. So the front never
// holds the flip for it, and the write-off pops nothing and raises no pop
// mark. The record stays a hole key, so the holes-clear mark stays absent,
// Land still reads the key for a put of the block and refills it, a copied
// put stays refused, an audit finds it recorded, and the adoption forgets
// it once no holder references it. What the write-off gives up is what the
// Volume stores only below the hole, which the run then frees.
//
// Cost: three point reads and two writes, in an operator's transaction.
func (r *Records) writeOffHole(ctx context.Context, key []byte) (bool, error) {
	// Require the hole record; a hole already written off is idempotent.
	val, hole, err := r.tx.Get(ctx, r.key(kindHole, key))
	if err != nil || !hole {
		return false, err
	}
	if bytes.Equal(val, holeWrittenOff) {
		return true, nil
	}

	// Format 13 checks the hole's namer index in this same transaction so
	// Land and write-off serialize without scanning every list.
	if r.heldFormat {
		return r.writeOffHoleHeld(ctx, key)
	}

	// Format 12 refuses a hole the settle front holds.
	front, err := r.tx.Exists(ctx, r.key(kindFront, key))
	if err != nil {
		return true, err
	}
	if front {
		return true, ErrHoleOwed
	}

	// Write it off, raising the add revision as every hole write does.
	if err := r.raiseAddRev(ctx); err != nil {
		return true, err
	}
	return true, r.tx.Set(ctx, r.key(kindHole, key), holeWrittenOff)
}

// hasLiveHoleNamer reports whether any marked child list under
// kindHoleNamer/<key> still names key without allocating a stale-key slice.
// When skipReleased is true, parked parents whose park already released their
// children do not count as live.
func (r *Records) hasLiveHoleNamer(ctx context.Context, key []byte, skipReleased bool) (bool, error) {
	live := false
	prefix := r.key(kindHoleNamer, key)
	err := r.scan(ctx, prefix, nil, func(parentKey []byte, _ func() ([]byte, error)) (bool, error) {
		// Check whether parentKey still holds a marked list naming key.
		listVal, exists, err := r.tx.Get(ctx, r.key(kindChildren, parentKey))
		if err != nil {
			return false, err
		}
		if exists && listMarked(listVal) {
			named := false
			if err := eachKey(listKeys(listVal), func(child []byte) error {
				if bytes.Equal(child, key) {
					named = true
				}
				return nil
			}); err != nil {
				return false, err
			}
			if named {
				if !skipReleased {
					live = true
					return false, nil
				}
				_, _, released, err := r.parkState(ctx, parentKey)
				if err != nil {
					return false, err
				}
				if !released {
					live = true
					return false, nil
				}
			}
		}
		return true, nil
	})
	return live, err
}

// liveHoleNamers scans kindHoleNamer/<key> and reports whether any marked child
// list still names key, along with stale namer keys that no longer hold key.
// When skipReleased is true (used only when forgetting an unreferenced hole,
// which deletes kindHole rather than writing holeWrittenOff), a parked parent
// whose park already released its children does not count as live. Malformed
// child lists fail closed with errBadBlockKey.
func (r *Records) liveHoleNamers(ctx context.Context, key []byte, skipReleased bool) (live bool, stale [][]byte, err error) {
	prefix := r.key(kindHoleNamer, key)
	err = r.scan(ctx, prefix, nil, func(parentKey []byte, _ func() ([]byte, error)) (bool, error) {
		// Check whether parentKey still holds a marked list naming key.
		listVal, exists, err := r.tx.Get(ctx, r.key(kindChildren, parentKey))
		if err != nil {
			return false, err
		}
		if exists && listMarked(listVal) {
			named := false
			if err := eachKey(listKeys(listVal), func(child []byte) error {
				if bytes.Equal(child, key) {
					named = true
				}
				return nil
			}); err != nil {
				return false, err
			}
			if named {
				if !skipReleased {
					live = true
					return false, nil
				}
				_, _, released, err := r.parkState(ctx, parentKey)
				if err != nil {
					return false, err
				}
				if !released {
					live = true
					return false, nil
				}
			}
		}
		stale = append(stale, bytes.Clone(append(bytes.Clone(prefix), parentKey...)))
		return true, nil
	})
	return live, stale, err
}

// writeOffHoleHeld performs the format 13 single-transaction write-off: it
// requires HeldUpgrade.Done, reads every namer entry under kindHoleNamer/<key>,
// refuses with ErrHoleOwed if any marked list still names key, drops stale
// namer entries, deletes any residual front key, and writes holeWrittenOff.
func (r *Records) writeOffHoleHeld(ctx context.Context, key []byte) (bool, error) {
	// Require the format 13 owe pass to have completed so pre-stamp lists
	// cannot lack namer entries.
	state, err := r.GetState(ctx)
	if err != nil {
		return true, err
	}
	if !state.GetHeldUpgrade().GetDone() {
		return true, ErrHeldUpgradeIncomplete
	}

	// Refuse if any marked list still names key (including parked/released
	// parents, which may be revived before the flip while holeWrittenOff
	// would permanently suppress pushOwed).
	live, stale, err := r.liveHoleNamers(ctx, key, false)
	if err != nil {
		return true, err
	}
	if live {
		return true, ErrHoleOwed
	}

	// Drop stale namer entries and any residual front key, then write off.
	for _, k := range stale {
		if err := r.tx.Delete(ctx, k); err != nil {
			return true, err
		}
	}
	if err := r.tx.Delete(ctx, r.key(kindFront, key)); err != nil {
		return true, err
	}
	if err := r.raiseAddRev(ctx); err != nil {
		return true, err
	}
	return true, r.tx.Set(ctx, r.key(kindHole, key), holeWrittenOff)
}

// writtenOff reports whether the block at key is a written-off hole. It
// reads the holes-clear mark, and the hole key only while the mark is
// absent, so it costs one point read while no hole is recorded.
func (r *Records) writtenOff(ctx context.Context, key []byte) (bool, error) {
	open, err := r.holesOpen(ctx)
	if err != nil || !open {
		return false, err
	}
	value, found, err := r.tx.Get(ctx, r.key(kindHole, key))
	return found && bytes.Equal(value, holeWrittenOff), err
}

// holesOpen reports whether a hole key may exist: the holes-clear mark is
// absent, as kindHolesClear describes. It reads one key.
func (r *Records) holesOpen(ctx context.Context) (bool, error) {
	clear, err := r.tx.Exists(ctx, r.key(kindHolesClear))
	return !clear, err
}

// holesHold reports whether a recorded hole may hold the flip: the
// holes-clear mark is absent and a hole key is not written off. It reads
// the mark, and without it every hole key and value, which a Volume
// carries only while an operator leaves a loss recorded.
func (r *Records) holesHold(ctx context.Context) (bool, error) {
	// Take the mark's word.
	open, err := r.holesOpen(ctx)
	if err != nil || !open {
		return false, err
	}

	// Stop at the first hole nobody wrote off.
	var holds bool
	err = r.scan(ctx, r.key(kindHole), nil, func(_ []byte, value func() ([]byte, error)) (bool, error) {
		v, err := value()
		holds = err == nil && !bytes.Equal(v, holeWrittenOff)
		return err == nil && !holds, err
	})
	return holds, err
}

// anyKey reports whether a key begins with prefix.
func (r *Records) anyKey(ctx context.Context, prefix []byte) (bool, error) {
	var found bool
	err := r.scan(ctx, prefix, nil, func([]byte, func() ([]byte, error)) (bool, error) {
		found = true
		return false, nil
	})
	return found, err
}

// upKey returns the key of the up page seq.
func (r *Records) upKey(seq uint64) []byte {
	return r.key(kindUpLog, binary.BigEndian.AppendUint64(nil, seq))
}

// downKey returns the key of the down page seq.
func (r *Records) downKey(seq uint64) []byte {
	return r.key(kindDownLog, binary.BigEndian.AppendUint64(nil, seq))
}

// downValue encodes a down page's value: its commit time, then its keys.
func downValue(at int64, keys ...[]byte) []byte {
	head := binary.BigEndian.AppendUint64(nil, uint64(at)) //nolint:gosec // decoded back to the same int64.
	return slices.Concat(append([][]byte{head}, keys...)...)
}

// downPage is one page of the down log.
type downPage struct {
	// at is its commit time in Unix milliseconds, and seq its down sequence.
	at  int64
	seq uint64
	// keys packs the block keys that lose one holder each.
	keys []byte
}

// scanUps calls fn with each up page from seq from on, in order, until fn
// returns false or an error. keys is valid only during the call.
func (r *Records) scanUps(ctx context.Context, from uint64, fn func(seq uint64, keys []byte) (bool, error)) error {
	seek := binary.BigEndian.AppendUint64(nil, from)
	return r.scan(ctx, r.key(kindUpLog), seek, func(key []byte, value func() ([]byte, error)) (bool, error) {
		if len(key) != 8 {
			return false, errors.New("liveness up page key is malformed")
		}
		v, err := value()
		if err != nil {
			return false, err
		}
		return fn(binary.BigEndian.Uint64(key), v)
	})
}

// scanDowns calls fn with each down page from seq from on, in order, until
// fn returns false or an error. The page's keys are valid only during the
// call.
func (r *Records) scanDowns(ctx context.Context, from uint64, fn func(p downPage) (bool, error)) error {
	seek := binary.BigEndian.AppendUint64(nil, from)
	return r.scan(ctx, r.key(kindDownLog), seek, func(key []byte, value func() ([]byte, error)) (bool, error) {
		v, err := value()
		if err != nil {
			return false, err
		}
		if len(key) != 8 || len(v) < 8 {
			return false, errors.New("liveness down page is malformed")
		}
		return fn(downPage{
			at:   int64(binary.BigEndian.Uint64(v)), //nolint:gosec // written from an int64.
			seq:  binary.BigEndian.Uint64(key),
			keys: v[8:],
		})
	})
}

// downCursor returns the sequence of the first down page left, which every
// down before it netted, or the down log's end when none is left, reading
// one key from the state's down cursor. Only an empty down log reads the log
// heads, so a reader with a page left does not conflict with a put.
func (r *Records) downCursor(ctx context.Context, state *LivenessState) (uint64, error) {
	// Read the first down page left.
	var cursor uint64
	found := false
	err := r.scanDowns(ctx, state.GetDownCursor(), func(p downPage) (bool, error) {
		cursor, found = p.seq, true
		return false, nil
	})
	if err != nil || found {
		return cursor, err
	}

	// None is left, so the cursor is the log's end.
	heads, err := r.LogHeads(ctx, state)
	return heads.GetDownSeq(), err
}

// deleteDown deletes the down page p.
func (r *Records) deleteDown(ctx context.Context, p downPage) error {
	return r.tx.Delete(ctx, r.downKey(p.seq))
}

// restampDown stamps the down page p at the time at, keeping its keys.
func (r *Records) restampDown(ctx context.Context, p downPage, at int64) error {
	return r.tx.Set(ctx, r.downKey(p.seq), downValue(at, p.keys))
}

// eachKey calls fn with each block key packed in keys, as a child list or a
// log page packs them.
func eachKey(keys []byte, fn func(key []byte) error) error {
	for len(keys) != 0 {
		key, ok := nextBlockKey(keys)
		if !ok {
			return errBadBlockKey
		}
		if err := fn(key); err != nil {
			return err
		}
		keys = keys[len(key):]
	}
	return nil
}

// countKeys returns how many block keys eachKey visits in keys before their
// end or a malformed one.
func countKeys(keys []byte) int {
	n := 0
	for key, ok := nextBlockKey(keys); ok; key, ok = nextBlockKey(keys) {
		n, keys = n+1, keys[len(key):]
	}
	return n
}

// queueKey returns the queue key of the Dead block at key with ripe.
func (r *Records) queueKey(ripe uint64, key []byte) []byte {
	return r.key(kindQueue, binary.BigEndian.AppendUint64(nil, ripe), key)
}

// parkedKey returns the parked key of the Dead block at key with ripe.
func (r *Records) parkedKey(ripe uint64, key []byte) []byte {
	return r.key(kindParked, binary.BigEndian.AppendUint64(nil, ripe), key)
}

// releasedKey returns the released key of the Dead block at key with ripe.
func (r *Records) releasedKey(ripe uint64, key []byte) []byte {
	return r.key(kindReleased, binary.BigEndian.AppendUint64(nil, ripe), key)
}

// queuePos returns the position on the free queue of the block at key,
// ripe at ripe: its queue key without the prefix and kind.
func queuePos(ripe uint64, key []byte) []byte {
	return append(binary.BigEndian.AppendUint64(nil, ripe), key...)
}

// queuedBlock is one entry of the free queue: the block at key, ripe at
// ripe.
type queuedBlock struct {
	ripe uint64
	key  []byte
}

// pos returns the entry's queue position, as queuePos returns it.
func (q queuedBlock) pos() []byte {
	return queuePos(q.ripe, q.key)
}

// enqueue writes the queue entry of the block at key, ripe at ripe, and
// notes it in queued. Every writer of a queue entry writes through it, so
// the collector learns each position its committed transactions wrote.
func (r *Records) enqueue(ctx context.Context, ripe uint64, key []byte) error {
	r.queued = append(r.queued, queuedBlock{ripe: ripe, key: bytes.Clone(key)})
	return r.tx.Set(ctx, r.queueKey(ripe, key), nil)
}

// scanQueue calls fn with each Dead block on the free queue in ripe order,
// from the entry at or after the queue position from, a ripe sequence and
// block key as queuePos returns, or from the start when from is nil, until
// fn returns false or an error.
func (r *Records) scanQueue(ctx context.Context, from []byte, fn func(ripe uint64, ref *block.BlockRef) (bool, error)) error {
	return r.scan(ctx, r.key(kindQueue), from, func(key []byte, _ func() ([]byte, error)) (bool, error) {
		if len(key) < 8 {
			return false, errBadBlockKey
		}
		ref, rest, err := ParseBlockKey(key[8:])
		if err != nil || len(rest) != 0 {
			return false, errBadBlockKey
		}
		return fn(binary.BigEndian.Uint64(key), ref)
	})
}

// ripeQueued reports whether the free queue holds a block at a ripe
// sequence no later than upTo, which the free has yet to take, reading at
// most one entry at or after the queue position from, and returns that
// entry's position, nil when it read none. Each entry deleted before it
// costs the read a step, so a caller that reads in the writer's
// transaction passes from a position a read snapshot found, as the flip
// does.
func (r *Records) ripeQueued(ctx context.Context, from []byte, upTo uint64) (bool, []byte, error) {
	var ripe bool
	var at []byte
	err := r.scanQueue(ctx, from, func(seq uint64, ref *block.BlockRef) (bool, error) {
		ripe, at = seq <= upTo, queuePos(seq, BlockKey(ref))
		return false, nil
	})
	return ripe, at, err
}

// popMark returns the pop mark and whether it exists, as kindPopMark
// describes, reading one key.
func (r *Records) popMark(ctx context.Context) (uint64, bool, error) {
	value, found, err := r.tx.Get(ctx, r.key(kindPopMark))
	if err != nil || !found {
		return 0, false, err
	}
	if len(value) != 8 {
		return 0, false, errors.New("liveness pop mark is malformed")
	}
	return binary.BigEndian.Uint64(value), true, nil
}

// raisePopMark raises the pop mark to at least seq, reading and writing one
// key.
func (r *Records) raisePopMark(ctx context.Context, seq uint64) error {
	mark, found, err := r.popMark(ctx)
	if err != nil || found && mark >= seq {
		return err
	}
	return r.tx.Set(ctx, r.key(kindPopMark), binary.BigEndian.AppendUint64(nil, seq))
}

// capPopMark lowers a pop mark above seq to seq, reading one key and
// writing it only when it lowers the mark. Only Adopt calls it, to end the
// recount's largest mark, as kindPopMark describes.
func (r *Records) capPopMark(ctx context.Context, seq uint64) error {
	mark, found, err := r.popMark(ctx)
	if err != nil || !found || mark <= seq {
		return err
	}
	return r.tx.Set(ctx, r.key(kindPopMark), binary.BigEndian.AppendUint64(nil, seq))
}

// HasProof reports whether ref has a completion proof, which says the store
// holds every block below it. It hides the proof of a hidden block, as
// Hidden describes, which answers absent, so a writer puts it again rather
// than naming it.
func (r *Records) HasProof(ctx context.Context, ref *block.BlockRef) (bool, error) {
	found, err := r.tx.Exists(ctx, r.key(kindProof, BlockKey(ref)))
	if err != nil || !found {
		return false, err
	}
	hidden, err := r.Hidden(ctx, ref)
	return !hidden, err
}

// SetProof records the completion proof of ref.
func (r *Records) SetProof(ctx context.Context, ref *block.BlockRef) error {
	return r.tx.Set(ctx, r.key(kindProof, BlockKey(ref)), nil)
}

// DeleteProof drops the completion proof of ref.
func (r *Records) DeleteProof(ctx context.Context, ref *block.BlockRef) error {
	return r.tx.Delete(ctx, r.key(kindProof, BlockKey(ref)))
}

// GetState returns the state record, or the zero state when it is missing.
func (r *Records) GetState(ctx context.Context) (*LivenessState, error) {
	// Read the record.
	state := &LivenessState{}
	value, found, err := r.tx.Get(ctx, r.key(kindState))
	if err == nil && found {
		err = state.UnmarshalVT(value)
	}
	if err != nil {
		return state, err
	}

	// Read a stale frees mark as frees off before normalizing the generation.
	if state.GetFrees() {
		mark, err := freesMark(state)
		if err != nil {
			return state, err
		}
		state.Frees = mark == state.GetFreesMark()
	}

	// No deletion proof survives a verifier change, including an earlier
	// flip or a settled generation's zero-holder counts. Reopen before any
	// caller sees the state, and recount frozen sweep counts through Adopt.
	// New records have no earlier proof to invalidate.
	if !found {
		state.GenerationVerifierRevision = ListVerifierRevision
	}

	// A proof authorizes frees only if the proving writer wrote its revision
	// with the flip. Older writers preserve unknown state fields verbatim,
	// and their flips leave an absent or run-completion mark, never flipMark.
	// Cost: one indexed point read per non-Open state read, no scan or lock.
	verified := true
	if found && state.GetGeneration() != Generation_GENERATION_OPEN {
		mark, _, err := r.tx.Get(ctx, r.key(kindUnmarked, runComplete))
		if err != nil {
			return state, err
		}
		verified = bytes.Equal(mark, flipMark)
	}
	if state.GetGenerationVerifierRevision() != ListVerifierRevision || !verified {
		state.Generation = Generation_GENERATION_OPEN
		state.GenerationVerifierRevision = ListVerifierRevision
		r.unadopt(state)
	}
	r.genKnown, r.gen = true, state.GetGeneration()
	return state, nil
}

// SetState writes the state record with its frees mark.
func (r *Records) SetState(ctx context.Context, state *LivenessState) error {
	// Mark the record, write it, and note its generation.
	mark, err := freesMark(state)
	if err != nil {
		return err
	}
	state.FreesMark = mark
	value, err := state.MarshalVT()
	if err != nil {
		return err
	}
	r.moved = r.moved || r.genKnown && r.gen != state.GetGeneration()
	r.genKnown, r.gen = true, state.GetGeneration()
	return r.tx.Set(ctx, r.key(kindState), value)
}

// freesEpoch salts every frees mark. Raising it makes each mark an earlier
// build wrote read as stale, so every Volume whose frees that build turned on
// reads as off and counts again at the next switch-on. Raise it when a build
// fixes a defect that left the records of a Volume adopted with frees on
// wrong in a way only a recount corrects.
//
// Epoch 1 follows the adoption's settle of holes: an earlier build left a
// hole punched behind the settle cursor uncounted and unmarked, and its
// refill of a hole an audit recorded after the recount that missed it gave
// the children no holder.
const freesEpoch = 1

// freesMark returns the frees mark of state: the FNV-1a hash of freesEpoch
// and the record without its mark and its unknown fields, as
// LivenessState.frees_mark describes. It leaves state as it found it.
func freesMark(state *LivenessState) (uint64, error) {
	// Hash the known fields alone, then put the mark and the rest back.
	mark, unknown := state.FreesMark, state.unknownFields
	state.FreesMark, state.unknownFields = 0, nil
	value, err := state.MarshalVT()
	state.FreesMark, state.unknownFields = mark, unknown
	h := fnv.New64a()
	_, _ = h.Write([]byte{freesEpoch})
	_, _ = h.Write(value)
	return h.Sum64(), err
}
