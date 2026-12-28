// Package sobject_stateindex addresses a SharedObject state as content: a
// Descriptor names the config and checkpoint records and the root of one index
// tree per list (key epochs, operations, positions, control messages). Each
// tree's leaves name records by record hash, in the list's sort order, so two
// states that share a subtree share its hash. A peer that holds one state can
// fetch another by walking only the nodes and records whose hashes it lacks,
// and every piece it fetches is checked against the hash that named it.
//
// A record hash is SHA-256 of the record's encoding. Descriptors and nodes
// hash under their own domain and the object ID, so a node never shares a hash
// with a record or with another object's node.
//
// Node boundaries depend only on keys: a node ends after a key whose boundary
// hash is zero modulo Fanout, once it has MinNodeEntries, or at
// MaxNodeEntries. Inserting one record
// therefore changes one leaf and its ancestors, not every node after it.
package sobject_stateindex

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
)

const (
	// Fanout is the expected number of entries of a node.
	Fanout = 128
	// MinNodeEntries is the fewest entries a node ends with, except the last
	// node of a level, so each level has at most a quarter of the entries of
	// the one below.
	MinNodeEntries = Fanout / 4
	// MaxNodeEntries ends a node that no boundary key ended. A node with
	// more entries is refused.
	MaxNodeEntries = 4 * Fanout
	// MaxLevel bounds a tree's height. A built tree of a list of n entries
	// has at most log_MinNodeEntries(n) levels above its leaves, four for
	// any list a state can hold, so a deeper tree is refused.
	MaxLevel = 5
	// MaxKeySize bounds an entry key: a position's height and hash.
	MaxKeySize = 8 + sha256.Size
)

// descriptorDomain and nodeDomain separate descriptor and node hashes from
// record hashes and from each other.
const (
	descriptorDomain = "spacewave sobject stateindex v1 descriptor"
	nodeDomain       = "spacewave sobject stateindex v1 node"
)

// Hash is a record, node or descriptor hash.
type Hash = [sha256.Size]byte

// ErrMalformed is returned for a descriptor, node or record that does not fit
// the index it is part of.
var ErrMalformed = errors.New("malformed state index")

// Record is a record a SOState holds.
type Record interface {
	// MarshalVT returns the record's encoding.
	MarshalVT() ([]byte, error)
}

// RecordHash returns the record hash of record: SHA-256 of its encoding. It
// covers signatures, unlike the record's own Hash, so two copies of one
// operation with different signatures have different record hashes.
func RecordHash(record Record) (Hash, error) {
	data, err := record.MarshalVT()
	if err != nil {
		return Hash{}, err
	}
	return sha256.Sum256(data), nil
}

// domainHash returns the hash of data, a descriptor or node of the object
// sharedObjectID, under domain.
func domainHash(domain, sharedObjectID string, data []byte) Hash {
	// Bind the domain and the length-prefixed object ID before the data.
	h := sha256.New()
	_, _ = h.Write([]byte(domain))
	_, _ = h.Write(binary.AppendUvarint(nil, uint64(len(sharedObjectID))))
	_, _ = h.Write([]byte(sharedObjectID))
	_, _ = h.Write(data)
	return Hash(h.Sum(nil))
}

// DescriptorHash returns the hash of an encoded descriptor of sharedObjectID.
func DescriptorHash(sharedObjectID string, data []byte) Hash {
	return domainHash(descriptorDomain, sharedObjectID, data)
}

// NodeHash returns the hash of an encoded node of sharedObjectID.
func NodeHash(sharedObjectID string, data []byte) Hash {
	return domainHash(nodeDomain, sharedObjectID, data)
}

// List identifies one of a state's indexed lists.
type List int

const (
	// ListKeyEpochs is SOState.KeyEpochs, keyed by epoch.
	ListKeyEpochs List = iota
	// ListOps is SOState.Ops, keyed by operation hash.
	ListOps
	// ListSequence is SOState.Sequence, keyed by height, then position hash.
	ListSequence
	// ListControlMessages is SOState.ControlMessages, keyed by message hash.
	ListControlMessages
)

// lists is every List, in descriptor order.
var lists = [...]List{ListKeyEpochs, ListOps, ListSequence, ListControlMessages}

// records returns the records of list in state.
func (l List) records(state *sobject.SOState) []Record {
	switch l {
	case ListKeyEpochs:
		return asRecords(state.GetKeyEpochs())
	case ListOps:
		return asRecords(state.GetOps())
	case ListSequence:
		return asRecords(state.GetSequence())
	case ListControlMessages:
		return asRecords(state.GetControlMessages())
	}
	return nil
}

// asRecords returns list as Records.
func asRecords[T Record](list []T) []Record {
	out := make([]Record, len(list))
	for i, r := range list {
		out[i] = r
	}
	return out
}

// key returns record's sort key in list l. SOState.Validate requires each list
// to be strictly increasing in this key.
func (l List) key(record Record) ([]byte, error) {
	switch r := record.(type) {
	case *sobject.SOKeyEpoch:
		return binary.BigEndian.AppendUint64(nil, r.GetEpoch()), nil
	case *sobject.SOOperation:
		return r.Hash(), nil
	case *sobject.SOSequence:
		height, err := r.UnmarshalHeight()
		if err != nil {
			return nil, err
		}
		return append(binary.BigEndian.AppendUint64(nil, height), r.Hash()...), nil
	case *sobject.SOControlMessage:
		return r.Hash(), nil
	}
	return nil, errors.Wrapf(ErrMalformed, "record %T in list %d", record, l)
}

// holds reports whether record is a record of list l.
func (l List) holds(record Record) bool {
	switch record.(type) {
	case *sobject.SOKeyEpoch:
		return l == ListKeyEpochs
	case *sobject.SOOperation:
		return l == ListOps
	case *sobject.SOSequence:
		return l == ListSequence
	case *sobject.SOControlMessage:
		return l == ListControlMessages
	}
	return false
}

// decode decodes a record of list l.
func (l List) decode(data []byte) (Record, error) {
	var record interface {
		Record
		UnmarshalVT([]byte) error
	}
	switch l {
	case ListKeyEpochs:
		record = &sobject.SOKeyEpoch{}
	case ListOps:
		record = &sobject.SOOperation{}
	case ListSequence:
		record = &sobject.SOSequence{}
	case ListControlMessages:
		record = &sobject.SOControlMessage{}
	default:
		return nil, errors.Wrapf(ErrMalformed, "list %d", l)
	}
	if err := record.UnmarshalVT(data); err != nil {
		return nil, errors.Wrapf(ErrMalformed, "list %d record of %d bytes: %v", l, len(data), err)
	}
	return record, nil
}

// root returns list l's root hash in d.
func (l List) root(d *Descriptor) []byte {
	switch l {
	case ListKeyEpochs:
		return d.GetKeyEpochs()
	case ListOps:
		return d.GetOps()
	case ListSequence:
		return d.GetSequence()
	case ListControlMessages:
		return d.GetControlMessages()
	default:
		return d.GetControlMessages()
	}
}

// setRoot sets list l's root hash in d.
func (l List) setRoot(d *Descriptor, h Hash) {
	switch l {
	case ListKeyEpochs:
		d.KeyEpochs = h[:]
	case ListOps:
		d.Ops = h[:]
	case ListSequence:
		d.Sequence = h[:]
	case ListControlMessages:
		d.ControlMessages = h[:]
	}
}

// boundary reports whether a node at level ends after key.
func boundary(level uint32, key []byte) bool {
	h := sha256.New()
	_, _ = h.Write(binary.BigEndian.AppendUint32(nil, level))
	_, _ = h.Write(key)
	return binary.BigEndian.Uint64(h.Sum(nil)[:8])%Fanout == 0
}
