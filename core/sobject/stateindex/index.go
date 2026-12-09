package sobject_stateindex

import (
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
}

// Build indexes state, a state of sharedObjectID. Invites are local to each
// peer and are not indexed.
func Build(sharedObjectID string, state *sobject.SOState) (*Index, error) {
	// Start an empty index.
	x := &Index{
		sharedObjectID: sharedObjectID,
		descriptor:     &Descriptor{},
		encoded:        make(map[Hash][]byte),
		nodes:          make(map[Hash]*Node),
		records:        make(map[Hash]Record),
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
		records := list.records(state)
		entries := make([]*Entry, 0, len(records))
		for _, record := range records {
			key, err := list.key(record)
			if err != nil {
				return nil, err
			}
			h, err := x.addRecord(record)
			if err != nil {
				return nil, err
			}
			entries = append(entries, &Entry{Key: key, Hash: h[:]})
		}
		root, err := x.buildTree(entries)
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
	x.root = DescriptorHash(sharedObjectID, data)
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
// and returns its root's hash. An empty list is one empty leaf.
func (x *Index) buildTree(entries []*Entry) (Hash, error) {
	for level := uint32(0); ; level++ {
		// End a node at each boundary key, once it has MinNodeEntries, or
		// at MaxNodeEntries, and at the level's last entry.
		var parents []*Entry
		start := 0
		for i, entry := range entries {
			n := i + 1 - start
			last := i+1 == len(entries)
			if !last && n < MaxNodeEntries && (n < MinNodeEntries || !boundary(level, entry.GetKey())) {
				continue
			}
			h, err := x.addNode(&Node{Level: level, Entries: entries[start : i+1]})
			if err != nil {
				return Hash{}, err
			}
			parents = append(parents, &Entry{Key: entries[start].GetKey(), Hash: h[:]})
			start = i + 1
		}

		// A level of one node is the root.
		switch {
		case len(entries) == 0:
			return x.addNode(&Node{Level: level})
		case len(parents) == 1:
			return Hash(parents[0].GetHash()), nil
		case level == MaxLevel:
			return Hash{}, errors.Wrap(ErrMalformed, "list is too large to index")
		}
		entries = parents
	}
}
