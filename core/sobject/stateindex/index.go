package sobject_stateindex

import (
	"bytes"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
)

// Index is the content index of one SOState: its descriptor and every node of
// its list trees, with the state's records by record hash. Build it once per
// state value; it is read-only afterward, so any number of streams may share
// it. It refers to the state's records and does not copy them, so the state
// must not change while the Index is in use.
type Index struct {
	// sharedObjectID is the object every node hash binds.
	sharedObjectID string
	// root is the descriptor's hash.
	root Hash
	// descriptor is the state's descriptor.
	descriptor *Descriptor
	// encoded holds the encoding of the descriptor and of every node by hash.
	encoded map[Hash][]byte
	// nodes holds every node by hash.
	nodes map[Hash]*Node
	// records holds every record of the state by record hash.
	records map[Hash]Record
	// leaves holds each list's records and leaf entries, in list order.
	leaves [len(lists)]leafList
	// starts holds every node of a non-empty tree by its first entry, so
	// Next finds the node that began at an entry it reused.
	starts map[*Entry]*treeNode
}

// leafList is one list's records and the leaf entry of each. An entry is never
// changed, so successive indexes share it.
type leafList struct {
	// records holds the records.
	records []Record
	// entries holds the entry that names each of records.
	entries []*Entry
}

// treeNode is a built node. Successive indexes share it.
type treeNode struct {
	// hash is the node's hash.
	hash Hash
	// node is the node, whose entries it owns, so sharing it does not retain
	// the rest of its level.
	node *Node
	// parent is the entry that names the node in the level above.
	parent *Entry
	// ended reports whether the node's own entries ended it, rather than the
	// end of its level.
	ended bool
}

// Build indexes state, a state of sharedObjectID. Invites are local to each
// peer and are not indexed.
func Build(sharedObjectID string, state *sobject.SOState) (*Index, error) {
	return Empty(sharedObjectID).Next(state)
}

// Next indexes state, a later state of the object x indexes, and returns what
// Build returns for it. x stays valid and the result does not retain it.
//
// SOState.Clone shares each signed record between states and nobody changes
// one, so Next takes the entry of a record it finds in x by pointer, and the
// node of a run of entries it finds in x, without encoding or hashing either.
// Each call compares one pointer and sets one map entry per record, and
// encodes and hashes the config, the checkpoint, the key epochs, the signed
// records x lacks and the nodes above them.
func (x *Index) Next(state *sobject.SOState) (*Index, error) {
	// Start an empty index with room for the state's records.
	prev := x
	records := 2 + len(state.GetKeyEpochs()) + len(state.GetOps()) + len(state.GetSequence()) + len(state.GetControlMessages())
	x = &Index{
		sharedObjectID: prev.sharedObjectID,
		descriptor:     &Descriptor{},
		encoded:        make(map[Hash][]byte),
		nodes:          make(map[Hash]*Node),
		records:        make(map[Hash]Record, records),
		starts:         make(map[*Entry]*treeNode),
	}

	// Name the config and the checkpoint.
	if state.GetConfig().SizeVT() == 0 {
		return nil, errors.Wrap(ErrMalformed, "state has no config")
	}
	config, err := x.addRecord(state.GetConfig())
	if err != nil {
		return nil, err
	}
	x.descriptor.ConfigRecord = config[:]
	if state.GetCheckpoint().SizeVT() != 0 {
		checkpoint, err := x.addRecord(state.GetCheckpoint())
		if err != nil {
			return nil, err
		}
		x.descriptor.CheckpointRecord = checkpoint[:]
	}

	// Build each list's tree.
	for _, list := range lists {
		if err := x.addList(prev, list, list.records(state)); err != nil {
			return nil, err
		}
		root, err := x.buildTree(prev, x.leaves[list].entries)
		if err != nil {
			return nil, err
		}
		list.setRoot(x.descriptor, root)
	}

	// Name the state by its descriptor.
	data, err := x.descriptor.MarshalVT()
	if err != nil {
		return nil, err
	}
	x.root = DescriptorHash(x.sharedObjectID, data)
	x.encoded[x.root] = data
	return x, nil
}

// Empty returns the index of a receiver of sharedObjectID that holds no state,
// so a Walk against it wants every piece. Its root names no state.
func Empty(sharedObjectID string) *Index {
	return &Index{sharedObjectID: sharedObjectID}
}

// Root returns the hash of the state's descriptor, which names the state.
func (x *Index) Root() Hash {
	return x.root
}

// Descriptor returns the state's descriptor. The caller must not modify it.
func (x *Index) Descriptor() *Descriptor {
	return x.descriptor
}

// Has reports whether h names the descriptor, a node or a record of the state.
func (x *Index) Has(h Hash) bool {
	if _, ok := x.encoded[h]; ok {
		return true
	}
	_, ok := x.records[h]
	return ok
}

// Get returns the encoding of the descriptor, node or record h names, and
// false when the state holds none.
func (x *Index) Get(h Hash) ([]byte, bool, error) {
	// Return a descriptor or node as encoded, and encode a record.
	if data, ok := x.encoded[h]; ok {
		return data, true, nil
	}
	record, ok := x.records[h]
	if !ok {
		return nil, false, nil
	}
	data, err := record.MarshalVT()
	return data, err == nil, err
}

// RecordHashes returns the record hash of each record of list, in list order.
// The caller must not modify the hashes.
func (x *Index) RecordHashes(list List) [][]byte {
	entries := x.leaves[list].entries
	hashes := make([][]byte, len(entries))
	for i, entry := range entries {
		hashes[i] = entry.GetHash()
	}
	return hashes
}

// node returns the node h names, if the state's trees hold it.
func (x *Index) node(h Hash) (*Node, bool) {
	n, ok := x.nodes[h]
	return n, ok
}

// record returns the record h names, if the state holds it.
func (x *Index) record(h Hash) (Record, bool) {
	r, ok := x.records[h]
	return r, ok
}

// addRecord holds record under its record hash.
func (x *Index) addRecord(record Record) (Hash, error) {
	h, err := RecordHash(record)
	if err != nil {
		return Hash{}, err
	}
	x.records[h] = record
	return h, nil
}

// addList holds the records of list and the leaf entry of each, taking the
// entry of each signed record prev shares. Both lists are in key order, so one
// pass finds every shared record. A list out of order only shares fewer.
func (x *Index) addList(prev *Index, list List, records []Record) error {
	// Share only signed records. A key epoch is copied with each state.
	var old leafList
	if list != ListKeyEpochs {
		old = prev.leaves[list]
	}

	// Name each record, moving at past the old records that sort before it.
	entries := make([]*Entry, len(records))
	at := 0
	for i, record := range records {
		// Skip the records the state dropped, unless the next one is shared.
		var key []byte
		if at == len(old.records) || old.records[at] != record {
			var err error
			if key, err = list.key(record); err != nil {
				return err
			}
			for at < len(old.records) && bytes.Compare(old.entries[at].GetKey(), key) < 0 {
				at++
			}
		}

		// Take the entry of a shared record.
		if at < len(old.records) && old.records[at] == record {
			entries[i] = old.entries[at]
			x.records[Hash(entries[i].GetHash())] = record
			at++
			continue
		}

		// Hash a record prev lacks.
		h, err := x.addRecord(record)
		if err != nil {
			return err
		}
		entries[i] = &Entry{Key: key, Hash: h[:]}
	}
	x.leaves[list] = leafList{records: records, entries: entries}
	return nil
}

// addNode holds node under its hash.
func (x *Index) addNode(node *Node) (Hash, error) {
	// Hold the node and its encoding under the hash of the encoding.
	data, err := node.MarshalVT()
	if err != nil {
		return Hash{}, err
	}
	h := NodeHash(x.sharedObjectID, data)
	x.encoded[h], x.nodes[h] = data, node
	return h, nil
}

// buildTree builds the tree over entries, a list's leaf entries in key order,
// and returns its root's hash, taking each node prev shares. An empty list is
// one empty leaf.
func (x *Index) buildTree(prev *Index, entries []*Entry) (Hash, error) {
	// Name an empty list by an empty leaf.
	if len(entries) == 0 {
		return x.addNode(&Node{})
	}

	// Build each level over the one below.
	for level := uint32(0); level <= MaxLevel; level++ {
		// Divide the level into nodes.
		var parents []*Entry
		for rest := entries; len(rest) != 0; {
			built, err := x.buildNode(prev, level, rest)
			if err != nil {
				return Hash{}, err
			}
			parents = append(parents, built.parent)
			rest = rest[len(built.node.GetEntries()):]
		}

		// A level of one node is the root.
		if len(parents) == 1 {
			return Hash(parents[0].GetHash()), nil
		}
		entries = parents
	}
	return Hash{}, errors.Wrap(ErrMalformed, "list is too large to index")
}

// buildNode holds and returns the node of level that starts rest, the entries
// left in the level.
func (x *Index) buildNode(prev *Index, level uint32, rest []*Entry) (*treeNode, error) {
	// Take the node prev built from the same entries.
	if built := prev.sharedNode(rest); built != nil {
		x.encoded[built.hash], x.nodes[built.hash] = prev.encoded[built.hash], built.node
		x.starts[rest[0]] = built
		return built, nil
	}

	// Build the node from the entries up to its end.
	n, ended := nodeEnd(level, rest)
	node := &Node{Level: level, Entries: slices.Clone(rest[:n])}
	h, err := x.addNode(node)
	if err != nil {
		return nil, err
	}
	built := &treeNode{hash: h, node: node, parent: &Entry{Key: rest[0].GetKey(), Hash: h[:]}, ended: ended}
	x.starts[rest[0]] = built
	return built, nil
}

// sharedNode returns the node of x that also starts rest, or nil. Where a node
// ends depends only on its entries and on whether the level ends with them, so
// a node of equal entries is the node unless the end of its level ended it and
// rest goes on. An entry is part of one level of one list's tree, so equal
// entries are at an equal level.
func (x *Index) sharedNode(rest []*Entry) *treeNode {
	// Find the node that began at the same entry.
	built := x.starts[rest[0]]
	if built == nil {
		return nil
	}

	// Require the same entries, and the same end.
	entries := built.node.GetEntries()
	if len(entries) > len(rest) || !built.ended && len(entries) != len(rest) || !slices.Equal(entries, rest[:len(entries)]) {
		return nil
	}
	return built
}

// nodeEnd returns how many entries of rest the node of level that starts it
// takes, and whether they end it rather than the end of the level. A node ends
// at a boundary key, once it has MinNodeEntries, or at MaxNodeEntries.
func nodeEnd(level uint32, rest []*Entry) (int, bool) {
	for n := MinNodeEntries; n < len(rest); n++ {
		if n == MaxNodeEntries || boundary(level, rest[n-1].GetKey()) {
			return n, true
		}
	}
	return len(rest), len(rest) == MaxNodeEntries
}
