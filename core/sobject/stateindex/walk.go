package sobject_stateindex

import (
	"bytes"
	"crypto/sha256"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
)

// pieceKind is what a wanted hash names.
type pieceKind int

const (
	// pieceDescriptor is a descriptor.
	pieceDescriptor pieceKind = iota
	// pieceNode is a node.
	pieceNode
	// pieceRecord is a record.
	pieceRecord
)

// want is a piece the Walk lacks.
type want struct {
	// kind is what the hash names.
	kind pieceKind
	// level is a node's required level, or -1 for a root, whose level the
	// node states.
	level int
}

// Walk finds the pieces of a remote state, named by its descriptor hash, that
// a receiver lacks, and assembles the state once it has them. A piece the held
// state's Index or the Staging has is not wanted, and a node the Index holds
// stands for its whole subtree. Each piece Add accepts matches the hash that
// named it and goes to the Staging. The Walk also keeps every piece it read,
// so another transfer that drops pieces from the shared Staging cannot break
// it. The assembled state is a candidate only: its records are authentic for
// their hashes, but the caller verifies the state against its held authority
// before committing it. A Walk is not safe for concurrent use.
type Walk struct {
	// sharedObjectID is the object every hash binds.
	sharedObjectID string
	// root is the remote descriptor's hash.
	root Hash
	// held indexes the receiver's state.
	held *Index
	// staging holds fetched pieces.
	staging *Staging
	// descriptor is the remote descriptor, once read.
	descriptor *Descriptor
	// nodes holds the nodes read from staging or Add.
	nodes map[Hash]*Node
	// records holds the encoding of each record read from staging or Add.
	records map[Hash][]byte
	// wants holds every piece still lacking.
	wants map[Hash]want
	// queue holds the wanted pieces Next has not returned, in the order the
	// walk found them.
	queue []Hash
}

// NewWalk starts a walk of the state root names, a state of the object held
// indexes, reading the pieces staging already has.
func NewWalk(root Hash, held *Index, staging *Staging) (*Walk, error) {
	w := &Walk{
		sharedObjectID: held.sharedObjectID,
		root:           root,
		held:           held,
		staging:        staging,
		nodes:          make(map[Hash]*Node),
		records:        make(map[Hash][]byte),
		wants:          make(map[Hash]want),
	}
	if root == held.Root() {
		w.descriptor = held.Descriptor()
		return w, nil
	}
	return w, w.need(root, want{kind: pieceDescriptor})
}

// Wants returns the hashes of the pieces still lacking, in hash order.
func (w *Walk) Wants() []Hash {
	out := make([]Hash, 0, len(w.wants))
	for h := range w.wants {
		out = append(out, h)
	}
	slices.SortFunc(out, func(a, b Hash) int { return bytes.Compare(a[:], b[:]) })
	return out
}

// Next returns a wanted piece it has not returned before, in the order the
// walk found them, and false when it returned every piece wanted so far. A
// fetch requests each piece Next returns once.
func (w *Walk) Next() (Hash, bool) {
	for len(w.queue) != 0 {
		h := w.queue[0]
		w.queue = w.queue[1:]
		if _, ok := w.wants[h]; ok {
			return h, true
		}
	}
	return Hash{}, false
}

// Fetched reports whether the walk read the piece h names, from the Staging
// or Add. A transfer that ends keeps or drops exactly these pieces.
func (w *Walk) Fetched(h Hash) bool {
	if _, ok := w.nodes[h]; ok {
		return true
	}
	if _, ok := w.records[h]; ok {
		return true
	}
	return h == w.root && w.descriptor != nil && w.root != w.held.Root()
}

// Done reports whether the walk lacks nothing.
func (w *Walk) Done() bool {
	return len(w.wants) == 0
}

// Add accepts data as the wanted piece h names, stages it, and wants the
// pieces it names in turn. It returns ErrMalformed for a piece that was not
// wanted, does not match h or does not parse, and ErrStagingFull when the
// Staging has no room; the walk is unchanged by either. Once the piece is
// accepted, Add reads the staged pieces it names as if each arrived again,
// and an error reading one of those leaves the walk partly expanded, so the
// caller must abandon it.
func (w *Walk) Add(h Hash, data []byte) error {
	// Check the piece against the hash that named it.
	wt, ok := w.wants[h]
	if !ok {
		return errors.Wrap(ErrMalformed, "piece was not requested")
	}
	if w.hash(wt.kind, data) != h {
		return errors.Wrap(ErrMalformed, "piece does not match its hash")
	}

	// Parse the piece, stage it, then record it and want what it names.
	descriptor, node, err := w.read(wt, data)
	if err != nil {
		return err
	}
	if err := w.staging.put(h, data); err != nil {
		return err
	}
	delete(w.wants, h)
	if descriptor != nil {
		w.descriptor = descriptor
	}
	if node != nil {
		w.nodes[h] = node
	}
	if wt.kind == pieceRecord {
		w.records[h] = data
	}
	return w.expand(h, wt)
}

// hash returns the hash of data as a piece of kind.
func (w *Walk) hash(kind pieceKind, data []byte) Hash {
	switch kind {
	case pieceDescriptor:
		return DescriptorHash(w.sharedObjectID, data)
	case pieceNode:
		return NodeHash(w.sharedObjectID, data)
	case pieceRecord:
		return sha256.Sum256(data)
	default:
		return sha256.Sum256(data)
	}
}

// read parses a descriptor or node piece and checks its shape. A record piece
// is read at assembly, against the list and key that name it.
func (w *Walk) read(wt want, data []byte) (*Descriptor, *Node, error) {
	switch wt.kind {
	case pieceDescriptor:
		d := &Descriptor{}
		if err := d.UnmarshalVT(data); err != nil {
			return nil, nil, errors.Wrap(ErrMalformed, err.Error())
		}
		if err := d.Validate(); err != nil {
			return nil, nil, err
		}
		return d, nil, nil
	case pieceNode:
		n := &Node{}
		if err := n.UnmarshalVT(data); err != nil {
			return nil, nil, errors.Wrap(ErrMalformed, err.Error())
		}
		if err := n.Validate(); err != nil {
			return nil, nil, err
		}
		if wt.level >= 0 && int(n.GetLevel()) != wt.level {
			return nil, nil, errors.Wrap(ErrMalformed, "node is at the wrong level")
		}
		return nil, n, nil
	case pieceRecord:
		return nil, nil, nil
	default:
		return nil, nil, nil
	}
}

// expand wants the pieces a read descriptor or node names.
func (w *Walk) expand(h Hash, wt want) error {
	switch wt.kind {
	case pieceDescriptor:
		if err := w.need(Hash(w.descriptor.GetConfigRecord()), want{kind: pieceRecord}); err != nil {
			return err
		}
		if checkpoint := w.descriptor.GetCheckpointRecord(); len(checkpoint) != 0 {
			if err := w.need(Hash(checkpoint), want{kind: pieceRecord}); err != nil {
				return err
			}
		}
		for _, list := range lists {
			if err := w.need(Hash(list.root(w.descriptor)), want{kind: pieceNode, level: -1}); err != nil {
				return err
			}
		}
	case pieceRecord:
		return nil
	case pieceNode:
		n := w.nodes[h]
		child := want{kind: pieceRecord}
		if n.GetLevel() != 0 {
			child = want{kind: pieceNode, level: int(n.GetLevel()) - 1}
		}
		for _, entry := range n.GetEntries() {
			if err := w.need(Hash(entry.GetHash()), child); err != nil {
				return err
			}
		}
	}
	return nil
}

// need wants the piece h names unless the held state has it or it was read,
// and reads it from the Staging when staged.
func (w *Walk) need(h Hash, wt want) error {
	// The held state has the piece, and a held node its whole subtree.
	if _, ok := w.nodes[h]; ok || w.held.Has(h) {
		return nil
	}
	if _, ok := w.wants[h]; ok {
		return nil
	}

	// Read a staged piece as if it arrived again, and queue a piece the
	// Staging lacks for Next.
	w.wants[h] = wt
	data, ok := w.staging.Get(h)
	if !ok {
		w.queue = append(w.queue, h)
		return nil
	}
	if err := w.Add(h, data); err != nil {
		delete(w.wants, h)
		return err
	}
	return nil
}

// Assemble returns the remote state as a candidate once the walk is done. It
// reads each tree from its root, checking every node's level and that its keys
// fall within its parent's range, and checks each record against its key. The
// config, checkpoint and key epochs are copies the candidate owns; signed
// records it shares with the held state.
func (w *Walk) Assemble() (*sobject.SOState, error) {
	// Assemble only a complete walk.
	if !w.Done() {
		return nil, errors.New("state walk is not done")
	}

	// Read the config and the checkpoint.
	state := &sobject.SOState{Config: &sobject.SharedObjectConfig{}}
	if err := w.decodeRecord(Hash(w.descriptor.GetConfigRecord()), state.Config); err != nil {
		return nil, err
	}
	if checkpoint := w.descriptor.GetCheckpointRecord(); len(checkpoint) != 0 {
		state.Checkpoint = &sobject.SOCheckpoint{}
		if err := w.decodeRecord(Hash(checkpoint), state.Checkpoint); err != nil {
			return nil, err
		}
	}

	// Read each list in key order.
	for _, list := range lists {
		err := w.readTree(Hash(list.root(w.descriptor)), -1, nil, nil, func(key []byte, h Hash) error {
			return w.appendRecord(state, list, key, h)
		})
		if err != nil {
			return nil, err
		}
	}
	return state, nil
}

// readTree calls leaf with each leaf entry of the subtree h names, in key
// order. level is the node's required level, or -1 at a root. A child node's
// first key equals lo, its parent's key for it, and its keys stay below hi,
// the parent's next key, when set.
func (w *Walk) readTree(h Hash, level int, lo, hi []byte, leaf func([]byte, Hash) error) error {
	// Find the node and check its place in the tree.
	n, ok := w.nodes[h]
	if !ok {
		if n, ok = w.held.node(h); !ok {
			return errors.Wrap(ErrMalformed, "tree names a missing node")
		}
	}
	entries := n.GetEntries()
	if level >= 0 && (int(n.GetLevel()) != level || len(entries) == 0) {
		return errors.Wrap(ErrMalformed, "node is at the wrong level")
	}
	if lo != nil && !bytes.Equal(entries[0].GetKey(), lo) {
		return errors.Wrap(ErrMalformed, "node does not start at its parent's key")
	}
	if hi != nil && len(entries) != 0 && bytes.Compare(entries[len(entries)-1].GetKey(), hi) >= 0 {
		return errors.Wrap(ErrMalformed, "node exceeds its parent's range")
	}

	// Visit the leaf entries, or each child within its range.
	for i, entry := range entries {
		if n.GetLevel() == 0 {
			if err := leaf(entry.GetKey(), Hash(entry.GetHash())); err != nil {
				return err
			}
			continue
		}
		next := hi
		if i+1 < len(entries) {
			next = entries[i+1].GetKey()
		}
		if err := w.readTree(Hash(entry.GetHash()), int(n.GetLevel())-1, entry.GetKey(), next, leaf); err != nil {
			return err
		}
	}
	return nil
}

// record returns the held record h names, or nil and its fetched encoding.
func (w *Walk) record(h Hash) (Record, []byte, error) {
	if record, ok := w.held.record(h); ok {
		return record, nil, nil
	}
	data, ok := w.records[h]
	if !ok {
		return nil, nil, errors.Wrap(ErrMalformed, "tree names a missing record")
	}
	return nil, data, nil
}

// decodeRecord fills out, the config or checkpoint, from the record h names.
func (w *Walk) decodeRecord(h Hash, out interface{ UnmarshalVT([]byte) error }) error {
	// Encode a held record, then decode it or a staged one into out.
	record, data, err := w.record(h)
	if err != nil {
		return err
	}
	if record != nil {
		if data, err = record.MarshalVT(); err != nil {
			return err
		}
	}
	if err := out.UnmarshalVT(data); err != nil {
		return errors.Wrapf(ErrMalformed, "%T of %d bytes: %v", out, len(data), err)
	}
	return nil
}

// appendRecord appends the record h names to list in state, after checking
// that its key in list is the key its leaf entry states. Records of different
// lists may share an encoding, so a held record of another list is decoded
// again as a record of list.
func (w *Walk) appendRecord(state *sobject.SOState, list List, key []byte, h Hash) error {
	// Find the record as a record of list.
	record, data, err := w.record(h)
	if err != nil {
		return err
	}
	if record != nil && !list.holds(record) {
		if data, err = record.MarshalVT(); err != nil {
			return err
		}
		record = nil
	}
	if record == nil {
		if record, err = list.decode(data); err != nil {
			return err
		}
	}

	// Require the key its leaf states.
	got, err := list.key(record)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, key) {
		return errors.Wrap(ErrMalformed, "record does not match its key")
	}

	// Append it, copying a held key epoch, which the candidate owns.
	switch r := record.(type) {
	case *sobject.SOKeyEpoch:
		state.KeyEpochs = append(state.KeyEpochs, r.CloneVT())
	case *sobject.SOOperation:
		state.Ops = append(state.Ops, r)
	case *sobject.SOSequence:
		state.Sequence = append(state.Sequence, r)
	case *sobject.SOControlMessage:
		state.ControlMessages = append(state.ControlMessages, r)
	}
	return nil
}
