// Package kvtx_block_pagetree implements the page tree: an ordered key/value
// tree of content-addressed pages whose shape depends on its keys alone.
//
// # Tree
//
// A tree is a stack of levels. Level 0 holds every key with its value, in key
// order, cut into leaf pages. Level h+1 holds one entry per page of level h:
// the first key of that page and the page's BlockRef, cut into internal pages
// by the same rule. The first level that fits in one page is the top, and the
// Root names that page directly with the key count and the height. No page
// sits above a level of one page, so the Root never points at a page with a
// single child. An empty tree stores no page. The Root also records the value
// size the tree's leaves are cut for, which is set when the tree is created.
//
// # Invariants
//
// Determinism. The Root is a function of the set of keys and values, of the
// tree's value size and of the store's hash type and transform. It does not
// depend on the order of the writes, on how they were batched into commits,
// or on whether the tree was loaded in bulk. Every write path runs the one
// chunker below over sorted entries, and a page has exactly one encoding.
//
// Shape from keys (A1). Whether a page ends after an entry is a function of
// the level, of the tree's value size and of the keys the page holds so far.
// Values, value sizes, value representations and child references never enter
// it. A value update, a change of a value's size and a move between an inline
// and an external value therefore change no boundary: the update rewrites the
// one leaf that holds the key and the one page above it on each level.
//
// Bounded pages (A2). Every page below the top is at least 512 bytes and at
// most 8 KiB in a tree of value size 0. See "Page boundaries" for the formula
// and its two exceptions.
//
// One hash per page (A4). A page stores no hash of itself or of its entries.
// Its BlockRef is its only hash, and two pages with equal references hold
// equal entries. A comparison of two trees skips a subtree whose reference
// both sides share.
//
// # Page encoding
//
// A page is one block with its own binary encoding:
//
//	page     = format level entry* restart* count
//	format   = 0x01                     one byte
//	level    = one byte                 0 for a leaf page
//	entry    = shared unshared tag suffix payload
//	shared   = uvarint                  bytes shared with the previous key
//	unshared = uvarint                  length of suffix
//	tag      = uvarint                  len(payload)<<3 | kind
//	restart  = uint32 little endian     offset of every 16th entry
//	count    = uint32 little endian     number of entries
//
// Keys are strictly ascending and nonempty. An entry's key is the first
// shared bytes of the previous entry's key followed by suffix (A5). shared is
// always the full length of the common prefix, except at a restart: entries
// 0, 16, 32 and so on store shared 0 and their whole key, and their offsets
// form the restart array. A lookup searches the restart keys in place, then
// scans at most 15 entries without building a key. A decoder rejects any
// other encoding of the same entries, so a page has one encoding.
//
// The payload of a leaf entry is its value, by kind:
//
//	0 inline   the value's bytes
//	1 blob     ref of a blob.Blob holding the value's bytes
//	2 block    ref of a block the caller stored with SetCursorAtKey
//	3 spilled  uvarint value length, then ref of a raw blob.Blob
//
// The payload of an internal entry is kind 4, the ref of the child page whose
// first key is the entry's key. A ref is the uvarint hash type followed by the
// digest, which is a BlockRef without its message framing.
//
// A ref to a block encoded under another transform conf than its page carries
// that conf's id, as BlockRef.transform_id does:
//
//	ref      = [marker id] hashtype digest
//	marker   = 0x00                     no hash type is zero
//	id       = uvarint                  nonzero id of an earlier conf
//
// A ref without a marker is encoded as before, and its block reads under the
// conf of the page that holds it. A page decoded under an earlier conf marks
// each of its unmarked refs with that conf's id before any reader holds it,
// so an entry a split or a merge moves into a page of the current conf keeps
// naming the conf of its subtree. A page written under the current conf
// drops the markers that name it. The marker is no part of a block's
// identity: comparisons, ChildID and the refs a put records use the hash
// alone. A marker of a conf below 128 costs 2 bytes, which the page bounds
// below do not count, so a page full of marked refs may pass 8 KiB by 2 bytes
// an entry until its entries are written again.
//
// # Values
//
// A byte value of at most 1 KiB (InlineValueLimit) is stored inline in its
// leaf (A6), whether it was written as bytes or as a cursor at a raw Blob. A
// longer byte value is a Blob block. A value set as a cursor at any other
// block is stored by reference. The page records each referenced block, so a
// put of the page carries every value and child reference to the collector.
//
// Inline values may overfill a leaf, since boundaries ignore them. A leaf
// whose encoding would exceed 8 KiB spills: it moves its longest inline
// values of more than 46 bytes to raw Blob blocks, longest first and lowest
// key first among equals, until it fits. The choice depends only on the
// page's own entries, so the page stays a function of them, and a spilled
// value reads back as the same bytes. A comparison of two trees treats an
// inline value and a spilled one as equal when their bytes are.
//
// # Page boundaries
//
// The chunker keeps two sums over the entries of the open page, both computed
// from keys alone. keyCost is the exact encoded size of an entry's shared,
// unshared and suffix fields, plus 4 bytes when the entry is a restart.
//
//	low     = 6 + sum(keyCost + valueMin)     least size of the page
//	nominal = 6 + sum(keyCost + valueBudget)  size with every value at budget
//
// In a tree of value size 0 a leaf has valueMin 1 (an empty inline value) and
// valueBudget 48. See "Value size" for the other trees. A value of at most 46
// bytes costs its true size, which is under the budget, and a longer one may
// be spilled to a reference, which costs at most 37 bytes. An internal page
// has valueMin 22 and valueBudget 36, the bounds of a child reference. After
// each entry the page ends when:
//
//	low >= 512, and
//	the page is a leaf or holds at least two entries, and
//	nominal >= 7168, or keyHash(level, key) < threshold
//
// The second condition makes every level at most half as long as the one
// below it, so the levels end in one page however long the keys are.
//
// threshold is one hash in twelve, wherever the key falls in its page, and
// keyHash is a 32-bit hash of the level and the entry's key. A page of keys
// that share little reaches the least size at a nominal size near 1 KiB and
// then runs twelve entries on average, which puts its mean nominal size at
// the 2 KiB target. The threshold does not rise with the page's size: a key
// then ended a page from one start and not from another, and keys that share
// long prefixes, which reach the least size at more than half the forced
// size, ended every page next to the least size, so one inserted key moved
// every boundary after it.
//
// The last page of a level ends where the keys end, so the rule may leave it
// with low under 512. Such a page joins the page before it when the joined
// page's nominal size is within 8192. The join reads the keys of the two
// pages alone, like the rule.
//
// Zero flips. Every term above is a function of the level and the keys of the
// open page, the entry count included. A value never enters keyCost, low,
// nominal or keyHash, so two trees with the same keys have the same
// boundaries on every level whatever their values hold. On an internal level
// the entries are the first keys of the pages below, which by induction
// depend on keys alone.
//
// Bounds. A page that ends by rule has low >= 512, and no encoding is smaller
// than low. An entry adds at least 4 to low and at most 12.75 times as much to
// nominal, so nominal reaches 7168 only after low passes 512, and the page
// then ends. Before its last entry a page has nominal below 7168, and an entry
// whose key costs at most 976 bytes adds at most 1024, so nominal stays within
// 8192. After spilling, every value costs at most its budget or the page
// already fits, so the encoding is at most 8192 bytes.
//
// Exceptions. The top page has no least size. A level's last page stays under
// 512 bytes when it cannot join: when the joined page's nominal size would
// pass 8192, which takes a page before it that ran close to the forced size.
// A page holding a key of more than 976 bytes may exceed 8 KiB. A leaf whose
// values are all references or at most 46 bytes cannot shrink by spilling,
// which the nominal bound already covers.
//
// Real sizes. A leaf's size lies between low and its nominal size plus its
// inline values. Over 12,000 World keys (graph quads with empty values and
// object records of 60 to 120 bytes) the leaves measure 513 bytes to 6.8 KiB
// with a median of 1.1 KiB and a mean of 1.5 KiB, and the internal pages 647
// bytes to 4.0 KiB with a mean of 1.6 KiB. Keys with empty values alone give leaves of about 1 KiB,
// since the budget reserves 48 bytes a value. Inline values of hundreds of
// bytes fill the same pages toward 8 KiB, where they spill: the boundaries
// cannot move to make room, because they follow the keys alone.
//
// # Value size
//
// A tree of rows has short keys and values of a hundred bytes or more. Numbered
// keys cost so little that the rule above gathers at least 81 of them in a leaf,
// which overflows and spills most of its rows to blocks of their own. The owner
// of such a tree creates it with NewSizedRoot, which records the typical length
// of its values. A leaf then has valueMin equal to the encoded size of a value of
// that length, and valueBudget the greater of that and 48. The rule is otherwise
// the same, so the shape is still a function of the keys, and a tree of value
// size 0 is cut exactly as before.
//
// Twelve entries of more than 128 bytes would carry a page past the target size,
// so above that the threshold rises in proportion to the value size, up to one
// hash in three at 512 bytes, the greatest size. Leaves of 20,000 numbered rows
// average 1.3 KiB for values of 60 bytes and 1.8 to 2.0 KiB for values of 110 to
// 450 bytes, and spill none.
//
// The size is a hint. Values shorter than it make smaller leaves, which may be
// under 512 bytes. Longer values make larger leaves, which spill past 8 KiB. An
// entry costs at most 1024 when its key costs at most 1024 less valueBudget.
//
// # Writes
//
// A transaction holds its writes in a sorted buffer (A7). A later write to a
// key replaces the earlier one, reads answer from the buffer before the tree,
// and iterators merge both. Commit applies the buffer in one pass from the
// leaves up: it loads each affected leaf once, runs the chunker from that
// leaf's first key until a new page ends where a stored page ended, writes
// each new page once, and repeats on the level above with the changed first
// keys. ApplyWriteBatch fills the same buffer, and ReplaceAll runs the same
// chunker over a sorted stream.
//
// Cost. A commit that changes the value of one key reads one page per level
// and writes one page per level, and the block that holds the Root. A commit
// that inserts or removes a key may also rewrite the pages after it up to
// the next stored boundary the new pages meet, and reads the level's last
// page or the one before it when the edit is next to a short last page. The
// new pages meet a stored boundary sooner the more entries a page may hold
// past its least size. Among keys that share little an insert rewrites 1.1
// leaves on average. Among numbered keys under one prefix, where a page
// needs 81 entries to reach the least size and is forced to end at 137, it
// rewrites 2 on average, and a run of tens of leaves about once in a
// hundred inserts. A lookup reads one page per
// level. A comparison of two trees reads the pages on the paths to the keys
// that differ, on both sides. No operation reads or writes in proportion to
// the size of the tree, and the tree holds no lock of its own: a transaction
// stages its pages in its block transaction, which publishes them.
package kvtx_block_pagetree
