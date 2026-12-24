package block

import (
	"sync"

	"github.com/s4wave/spacewave/net/hash"
)

// readMemoBudget bounds the decoded heap one read-only transaction's memo
// retains, in bytes. It covers the distinct tree pages a request's reads
// descend through, a few hundred at most, and stops admitting once full, so a
// long snapshot that scans a tree keeps only the pages it read first.
const readMemoBudget = 4 << 20

// readMemoKey identifies one immutable stored block by its hash and the
// transform its parent records for it. It is an array, so a lookup allocates
// nothing.
type readMemoKey struct {
	digest      [digestRefLen]byte
	size        uint8
	hashType    hash.HashType
	transformID uint32
}

// newReadMemoKey returns the memo key of ref, or false for an empty reference
// or a digest longer than every supported hash type.
func newReadMemoKey(ref *BlockRef) (readMemoKey, bool) {
	// Require a digest that fits the key.
	var key readMemoKey
	h := ref.GetHash()
	digest := h.GetHash()
	if len(digest) == 0 || len(digest) > digestRefLen {
		return key, false
	}

	// Copy the digest and the identities that select its decoding.
	key.size = uint8(len(digest)) //nolint:gosec // bounded by digestRefLen above.
	copy(key.digest[:], digest)
	key.hashType = h.GetHashType()
	key.transformID = ref.GetTransformId()
	return key, true
}

// readMemo holds the read data of the blocks a read-only transaction decoded
// through its ReadCursors, so a later follow of the same reference from a fresh
// reader, such as a lookup that starts again at the tree's root, returns the
// block without a decoded-cache pool lookup or a store read, as a writable
// transaction's cursor tree keeps the pages it loads.
//
// An entry is the immutable read data a durable decoded-cache admission
// attached, so it carries the scope, invalidation epochs and removal
// generation it was admitted under, and a get applies the same checks a
// reader's retained link does: a scope change, an invalidation or a durable
// removal falls back to the normal path. A staged block is never admitted, so
// it never enters the memo. Unlike the pool, the memo keeps its blocks alive
// past pool eviction until the transaction ends, and it retains at most
// readMemoBudget bytes of decoded heap, admitting only blocks whose heap size
// it can measure. Readers sharing the transaction across goroutines use it
// concurrently, so mtx guards every field.
type readMemo struct {
	mtx sync.Mutex
	// blocks maps each memoized reference to its admitted read data.
	blocks map[readMemoKey]*decodedBlockReadData
	// cost is the decoded heap the blocks retain, at most readMemoBudget.
	cost int
}

// get returns the read data memoized at key, or nil. The caller validates it.
func (m *readMemo) get(key readMemoKey) *decodedBlockReadData {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	return m.blocks[key]
}

// put memoizes data at key while the budget allows. A key already memoized
// keeps its first entry until that entry fails validation.
func (m *readMemo) put(key readMemoKey, data *decodedBlockReadData) {
	// Measure the block's heap, skipping a block that cannot report it.
	if data == nil {
		return
	}
	cost := decodedBlockHeapCost(data.block)
	if cost <= 0 {
		return
	}

	// Admit the block while it fits in the remaining budget.
	m.mtx.Lock()
	defer m.mtx.Unlock()
	if prev := m.blocks[key]; prev != nil {
		if prev == data {
			return
		}
		m.cost -= decodedBlockHeapCost(prev.block)
	}
	if m.cost+cost > readMemoBudget {
		delete(m.blocks, key)
		return
	}
	if m.blocks == nil {
		m.blocks = make(map[readMemoKey]*decodedBlockReadData)
	}
	m.blocks[key] = data
	m.cost += cost
}

// reset drops every memoized block.
func (m *readMemo) reset() {
	m.mtx.Lock()
	m.blocks, m.cost = nil, 0
	m.mtx.Unlock()
}

// decodedBlockHeapCost returns the decoded heap blk retains, its encoded size
// when it reports no heap size, or zero when it reports neither.
func decodedBlockHeapCost(blk Block) int {
	if sizer, ok := blk.(DecodedBlockHeapSizer); ok {
		return sizer.DecodedHeapSize()
	}
	if sizer, ok := blk.(decodedBlockCacheSizer); ok {
		return sizer.SizeVT()
	}
	return 0
}

// readMemoOf returns the transaction's read memo, or nil for a writable
// transaction, whose clean-subtree readers leave reuse to the decoded-block
// cache.
func (t *Transaction) readMemoOf() *readMemo {
	if t == nil || !t.readOnly.Load() {
		return nil
	}
	return &t.memo
}

// DropReadMemo releases the blocks a read-only transaction memoized. A
// snapshot drops them when it ends, rather than when its transaction becomes
// unreachable. A later read refills the memo.
func (t *Transaction) DropReadMemo() {
	if t != nil {
		t.memo.reset()
	}
}
