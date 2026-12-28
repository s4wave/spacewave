package sobject

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
	"sync"

	"github.com/pkg/errors"
)

// SOOperationSet is a set of verified operations of one shared object above
// its checkpoint. Adding operations in any order yields the same set, heads
// and evidence.
type SOOperationSet struct {
	sharedObjectID string
	ops            map[string]*SOOperationInner
	byAuthorSeq    map[soAuthorSeq][]string
	// keySlab backs single-operation byAuthorSeq slices without per-op allocations.
	keySlab []string
	// authors holds the last covered operation of each author.
	authors map[string]*SOOperationPosition
	// sequence is the resolved sequence above the checkpoint.
	sequence soSequence

	// placedMtx guards placed.
	placedMtx sync.Mutex
	// placed is the replay order, computed once for the operations and
	// sequence the set holds, or nil until then.
	placed *soOrder
}

// soAuthorSeq identifies one position in one author's chain.
type soAuthorSeq struct {
	author string
	nonce  uint64
}

// NewSOOperationSet returns an empty operation set for one shared object above
// checkpoint, which may be nil before the first checkpoint.
func NewSOOperationSet(sharedObjectID string, checkpoint *SOCheckpointInner) *SOOperationSet {
	return newSOOperationSetCap(sharedObjectID, checkpoint, 0)
}

// newSOOperationSetCap returns an empty operation set pre-sized for capacity operations.
func newSOOperationSetCap(sharedObjectID string, checkpoint *SOCheckpointInner, capacity int) *SOOperationSet {
	// Index the authors the checkpoint covers.
	s := &SOOperationSet{
		sharedObjectID: sharedObjectID,
		ops:            make(map[string]*SOOperationInner, capacity),
		byAuthorSeq:    make(map[soAuthorSeq][]string, capacity),
		authors:        make(map[string]*SOOperationPosition, len(checkpoint.GetAuthors())),
	}
	if capacity > 0 {
		s.keySlab = make([]string, 0, capacity)
	}
	for _, author := range checkpoint.GetAuthors() {
		s.authors[author.GetPeerId()] = author
	}

	// Start the sequence at the checkpoint's head.
	s.sequence = soSequence{base: checkpoint.GetSequence()}
	if s.sequence.base == nil {
		s.sequence.base = &SOSequenceHead{}
	}
	return s
}

// setSequence resolves the sequence above the checkpoint from records under
// sequencer. Order places the sequenced operations first, and StablePoint
// stops at them while the sequence is open.
func (s *SOOperationSet) setSequence(sequencer *SOSequencer, records []*SOSequence, verify verifySequenceFunc) {
	s.sequence = resolveSequence(s.sequence.base, sequencer, records, verify)
	s.placed = nil
}

// Covers reports whether the checkpoint below the set covers the operation
// at nonce in peerID's chain.
func (s *SOOperationSet) Covers(peerID string, nonce uint64) bool {
	author, ok := s.authors[peerID]
	return ok && nonce <= author.GetNonce()
}

// links returns the positions an operation references: its causal parents, then
// its author's previous operation.
func links(inner *SOOperationInner) []*SOOperationPosition {
	parents := inner.GetParents()
	if len(inner.GetPrevOpHash()) == 0 {
		return parents
	}
	prev := &SOOperationPosition{PeerId: inner.GetPeerId(), Nonce: inner.GetNonce() - 1, OpHash: inner.GetPrevOpHash()}
	return append(slices.Clip(parents), prev)
}

// Add verifies op and adds it. It reports false when the set already holds it
// or the checkpoint covers it. An author's second operation at one sequence is
// kept as evidence.
func (s *SOOperationSet) Add(op *SOOperation) (bool, error) {
	inner, err := op.Verify(s.sharedObjectID)
	if err != nil {
		return false, err
	}
	return s.insert(string(op.Hash()), inner), nil
}

// insert adds the verified body inner of the operation with hash key. It reports
// false when the set already holds the operation or the checkpoint covers it.
func (s *SOOperationSet) insert(key string, inner *SOOperationInner) bool {
	// Skip an operation the checkpoint or the set holds.
	if s.Covers(inner.GetPeerId(), inner.GetNonce()) {
		return false
	}
	if _, ok := s.ops[key]; ok {
		return false
	}

	// Index it by hash and by its author position, and order it with the
	// rest when next asked.
	s.placed = nil
	s.ops[key] = inner
	pos := soAuthorSeq{author: inner.GetPeerId(), nonce: inner.GetNonce()}
	if cur := s.byAuthorSeq[pos]; len(cur) == 0 && len(s.keySlab) < cap(s.keySlab) {
		i := len(s.keySlab)
		s.keySlab = append(s.keySlab, key)
		s.byAuthorSeq[pos] = s.keySlab[i : i+1 : i+1]
	} else {
		s.byAuthorSeq[pos] = append(cur, key)
	}
	return true
}

// Len returns the number of operations in the set.
func (s *SOOperationSet) Len() int {
	return len(s.ops)
}

// Heads returns the operations in the set and the checkpoint's author heads
// that no operation in the set references, in hash order.
func (s *SOOperationSet) Heads() []*SOOperationPosition {
	// Collect every hash an operation references.
	named := make(map[string]struct{}, len(s.ops))
	for _, inner := range s.ops {
		for _, link := range links(inner) {
			named[string(link.GetOpHash())] = struct{}{}
		}
	}

	// The heads are the operations and checkpoint heads left unreferenced.
	heads := make([]*SOOperationPosition, 0, len(s.ops)+len(s.authors))
	for key, inner := range s.ops {
		if _, ok := named[key]; !ok {
			heads = append(heads, &SOOperationPosition{PeerId: inner.GetPeerId(), Nonce: inner.GetNonce(), OpHash: []byte(key)})
		}
	}
	for _, author := range s.authors {
		if _, ok := named[string(author.GetOpHash())]; !ok {
			heads = append(heads, author)
		}
	}
	slices.SortFunc(heads, compareOpHash)
	return heads
}

// AuthorHead returns the nonce and hash of peerID's latest operation in the
// set or its checkpoint, or 0 and nil when it has written none.
func (s *SOOperationSet) AuthorHead(peerID string) (uint64, []byte) {
	// Start from the checkpoint's last covered operation.
	var nonce uint64
	var head []byte
	if author, ok := s.authors[peerID]; ok {
		nonce, head = author.GetNonce(), author.GetOpHash()
	}

	// Raise it to the author's highest operation in the set.
	for key, inner := range s.ops {
		if inner.GetPeerId() == peerID && inner.GetNonce() > nonce {
			nonce, head = inner.GetNonce(), []byte(key)
		}
	}
	return nonce, head
}

// CoveredNonce returns the nonce through which the checkpoint below the set
// covers peerID's chain, 0 when it covers none of it.
func (s *SOOperationSet) CoveredNonce(peerID string) uint64 {
	return s.authors[peerID].GetNonce()
}

// CountAbove returns the number of peerID's operations in the set above nonce.
func (s *SOOperationSet) CountAbove(peerID string, nonce uint64) int {
	var n int
	for _, inner := range s.ops {
		if inner.GetPeerId() == peerID && inner.GetNonce() > nonce {
			n++
		}
	}
	return n
}

// AuthorAt returns the hash of peerID's operation at nonce in the set. It
// fails when the set holds none there, or several operations at that nonce
// (equivocation).
func (s *SOOperationSet) AuthorAt(peerID string, nonce uint64) ([]byte, error) {
	keys := s.byAuthorSeq[soAuthorSeq{author: peerID, nonce: nonce}]
	switch len(keys) {
	case 0:
		return nil, errors.Errorf("no operation of %s at nonce %d above the checkpoint", peerID, nonce)
	case 1:
		return []byte(keys[0]), nil
	default:
		return nil, errors.Errorf("%s signed %d operations at nonce %d", peerID, len(keys), nonce)
	}
}

// Get returns the verified body of the operation with hash h, or nil. A nil
// set holds none.
func (s *SOOperationSet) Get(h []byte) *SOOperationInner {
	if s == nil {
		return nil
	}
	return s.ops[string(h)]
}

// Find returns the hash of peerID's operation with localID, or nil.
func (s *SOOperationSet) Find(peerID, localID string) []byte {
	for key, inner := range s.ops {
		if inner.GetPeerId() == peerID && inner.GetLocalId() == localID {
			return []byte(key)
		}
	}
	return nil
}

// Ancestors returns the operations in the set that the operation with hash h
// descends from, through its author chain and its causal parents. Like Order,
// it does not follow a link to a position the checkpoint covers.
func (s *SOOperationSet) Ancestors(h []byte) map[string]struct{} {
	ancestors := make(map[string]struct{})
	stack := []string{string(h)}
	for len(stack) != 0 {
		// Visit the links of the next operation the set holds.
		inner := s.ops[stack[len(stack)-1]]
		stack = stack[:len(stack)-1]
		if inner == nil {
			continue
		}

		// Record each link the first time it is reached.
		for _, link := range links(inner) {
			key := string(link.GetOpHash())
			if _, ok := ancestors[key]; ok || s.Covers(link.GetPeerId(), link.GetNonce()) {
				continue
			}
			if _, ok := s.ops[key]; ok {
				ancestors[key] = struct{}{}
				stack = append(stack, key)
			}
		}
	}
	return ancestors
}

// Order returns the replay order of the operations whose ancestry the set or
// its checkpoint holds. The sequenced operations come first, in sequence order.
// The rest follow in a topological order of the operation DAG with concurrent
// operations in byte order of their hashes. Every member holding the same
// operations and positions above the same checkpoint computes the same order. A
// link to a position the checkpoint covers is satisfied, even when the set
// holds an operation with its hash, so placement never depends on which other
// operations have arrived. An operation referencing one the set lacks and the
// checkpoint does not cover waits, with its descendants, until the missing
// operation arrives. An operation that arrives after the checkpoint covered
// what the operation references, such as an edit from a device off the trimming
// roster, is placed above the checkpoint. The set computes the order once and
// shares it, so callers must not modify it.
func (s *SOOperationSet) Order() [][]byte {
	return s.order().order
}

// soOrder is the replay order with the sequence's share of it.
type soOrder struct {
	// order is the replay order.
	order [][]byte
	// sequenced is the length of the prefix the sequence placed.
	sequenced int
	// tail is the last position the prefix consumed, or the base.
	tail *SOSequenceHead
	// complete is set when the prefix consumed every resolved position.
	complete bool
}

// order returns the replay order and the sequenced prefix, computing them on
// the first call after the set changed. The order is clipped, so a caller's
// append copies it.
func (s *SOOperationSet) order() soOrder {
	s.placedMtx.Lock()
	defer s.placedMtx.Unlock()
	if s.placed == nil {
		placed := s.placeOrder()
		placed.order = slices.Clip(placed.order)
		s.placed = &placed
	}
	return *s.placed
}

// placeOrder computes the replay order and the sequenced prefix.
func (s *SOOperationSet) placeOrder() soOrder {
	// Place the sequenced operations in sequence order, skipping covered
	// and repeated ones, until one is missing or references an unplaced
	// operation.
	out := soOrder{order: make([][]byte, 0, len(s.ops)), tail: s.sequence.base, complete: true}
	placed := make(map[string]struct{}, len(s.ops))
	for _, pos := range s.sequence.positions {
		key := string(pos.op.GetOpHash())
		_, repeated := placed[key]
		if !repeated && !s.Covers(pos.op.GetPeerId(), pos.op.GetNonce()) {
			inner := s.ops[key]
			if inner == nil || !s.linksPlaced(inner, placed) {
				out.complete = false
				break
			}
			placed[key] = struct{}{}
			out.order = append(out.order, []byte(key))
		}
		out.tail = pos.head
	}
	out.sequenced = len(out.order)

	// Count the unplaced links of every other operation and index its
	// children.
	pending := make(map[string]int, len(s.ops))
	children := make(map[string][]string, len(s.ops))
	var ready []string
	for key, inner := range s.ops {
		if _, ok := placed[key]; ok {
			continue
		}
		n := 0
		for _, link := range links(inner) {
			h := string(link.GetOpHash())
			if _, ok := placed[h]; ok || s.Covers(link.GetPeerId(), link.GetNonce()) {
				continue
			}
			children[h] = append(children[h], key)
			n++
		}
		pending[key] = n
		if n == 0 {
			ready = append(ready, key)
		}
	}
	slices.Sort(ready)

	// Place the lowest ready operation and release its children. A missing
	// link is never placed, so its descendants stay pending.
	for len(ready) != 0 {
		key := ready[0]
		ready = ready[1:]
		out.order = append(out.order, []byte(key))
		for _, child := range children[key] {
			if pending[child]--; pending[child] == 0 {
				i, _ := slices.BinarySearch(ready, child)
				ready = slices.Insert(ready, i, child)
			}
		}
	}
	return out
}

// linksPlaced reports whether every link of inner is placed or covered.
func (s *SOOperationSet) linksPlaced(inner *SOOperationInner, placed map[string]struct{}) bool {
	for _, link := range links(inner) {
		if _, ok := placed[string(link.GetOpHash())]; !ok && !s.Covers(link.GetPeerId(), link.GetNonce()) {
			return false
		}
	}
	return true
}

// SequenceTail returns a copy of the last position of the resolved sequence,
// or of the checkpoint's position when the sequence holds none above it. It
// returns nil before the first position.
func (s *SOOperationSet) SequenceTail() *SOSequenceHead {
	tail := s.sequence.base
	if n := len(s.sequence.positions); n != 0 {
		tail = s.sequence.positions[n-1].head
	}
	if tail.GetHeight() == 0 {
		return nil
	}
	return tail.CloneVT()
}

// Unordered returns how many edits of the order the appointed sequencer has
// not placed. Acknowledgments are not edits and do not count. It is zero under
// Merge.
func (s *SOOperationSet) Unordered() int {
	// Merge appoints no sequencer, so nothing waits.
	if s.sequence.sequencer == "" {
		return 0
	}

	// Count the edits after the last placed position.
	placed := s.order()
	n := 0
	for _, key := range placed.order[placed.sequenced:] {
		if !s.ops[string(key)].IsAcknowledgment() {
			n++
		}
	}
	return n
}

// SequenceHead returns the last position a checkpoint covering prefix, a
// prefix of Order, covers: the last position before the first one whose
// operation is neither covered nor in prefix. It is the checkpoint's position
// when the prefix holds no sequenced operation.
func (s *SOOperationSet) SequenceHead(prefix [][]byte) *SOSequenceHead {
	// Mark the prefix.
	in := make(map[string]struct{}, len(prefix))
	for _, h := range prefix {
		in[string(h)] = struct{}{}
	}

	// Advance through the positions whose operations the checkpoint covers.
	head := s.sequence.base
	for _, pos := range s.sequence.positions {
		if _, ok := in[string(pos.op.GetOpHash())]; !ok && !s.Covers(pos.op.GetPeerId(), pos.op.GetNonce()) {
			break
		}
		head = pos.head
	}
	return head
}

// Equivocated reports whether the author of the operation with hash h signed
// another operation at the same sequence.
func (s *SOOperationSet) Equivocated(h []byte) bool {
	inner, ok := s.ops[string(h)]
	if !ok {
		return false
	}
	return len(s.byAuthorSeq[soAuthorSeq{author: inner.GetPeerId(), nonce: inner.GetNonce()}]) > 1
}

// Equivocations returns every author sequence with more than one operation,
// ordered by author and sequence.
func (s *SOOperationSet) Equivocations() []SOEquivocation {
	var out []SOEquivocation
	for pos, keys := range s.byAuthorSeq {
		if len(keys) < 2 {
			continue
		}
		hashes := make([][]byte, len(keys))
		for i, key := range keys {
			hashes[i] = []byte(key)
		}
		slices.SortFunc(hashes, bytes.Compare)
		out = append(out, SOEquivocation{PeerID: pos.author, Nonce: pos.nonce, Hashes: hashes})
	}
	slices.SortFunc(out, func(a, b SOEquivocation) int {
		if c := strings.Compare(a.PeerID, b.PeerID); c != 0 {
			return c
		}
		return cmp.Compare(a.Nonce, b.Nonce)
	})
	return out
}

// CoveredPrefix returns how many of the first operations of order, an order
// of this set's operations, checkpoint covers. It returns -1 when checkpoint
// covers an operation after one it does not cover, or references an author head
// this set neither holds among the covered operations nor covers itself: a
// member missing a covered operation, or holding another that sorts among
// them, cannot tell what the covered operations reached.
func (s *SOOperationSet) CoveredPrefix(order [][]byte, checkpoint *SOCheckpointInner) int {
	// Count the leading operations checkpoint covers.
	covers := NewSOOperationSet(s.sharedObjectID, checkpoint)
	covered := func(h []byte) bool {
		inner := s.Get(h)
		return inner != nil && covers.Covers(inner.GetPeerId(), inner.GetNonce())
	}
	n := 0
	for n < len(order) && covered(order[n]) {
		n++
	}

	// No later operation may be covered.
	if slices.ContainsFunc(order[n:], covered) {
		return -1
	}

	// Each author head checkpoint references is among them or below this
	// set's checkpoint.
	prefix := make(map[string]struct{}, n)
	for _, h := range order[:n] {
		prefix[string(h)] = struct{}{}
	}
	for _, author := range checkpoint.GetAuthors() {
		if _, ok := prefix[string(author.GetOpHash())]; !ok && !s.Covers(author.GetPeerId(), author.GetNonce()) {
			return -1
		}
	}
	return n
}
