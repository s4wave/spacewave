package store_kvkey

import (
	"bytes"
	"strconv"
)

// FormatVersion is the version of the key layout KVKey builds.
//
// Version 0 keyed each block by the base58 text of its marshaled ref.
// Version 1 keys each block by the marshaled ref bytes.
// Version 2 stores the reference graph as edge records instead of a Cayley
// quad store.
// Version 3 encodes each block node of the graph as its hash type and digest
// instead of its base58 IRI.
// Version 4 keeps the edges from each block in one child list record instead
// of a record per direction for each edge.
// Version 5 keys are those of version 4. Every build that opens the store logs
// the blocks each graph write creates or changes in the young log, so a
// record that the log is complete survives restarts.
// Version 6 keys are those of version 5. Its graph keeps the shared counts,
// complete or being built by the sharing walk, whose state record records
// whether the shared counts are complete or being built.
// Version 7 keeps liveness in child lists, named roots, count records and a
// journal under the prefix the graph held. The store keeps the graph's child
// lists in place and carries its named roots across.
// Version 8 keys are those of version 7. A cache fill journals its children's
// holders in a fill record instead of writing a fill mark, so a version 7
// store opens unadopted and its adoption counts the lists format 7's fills
// left without holders.
// Version 9 keys are those of version 8. A block at zero keeps a zero count
// record with its ripe sequence and a key in the ripe queue, a due cascade
// keeps a cascade record, and the journal keeps no up index, so a version 7
// or 8 store opens unadopted and its adoption counts in the new encoding.
// Version 10 keys are those of version 9. Liveness keeps an up log and a
// down log of pages in place of the journal, cascade and fill records, a
// block holds its children until its free, and a zero count record carries
// its ripe sequence in eight big-endian bytes, so a version 7, 8 or 9 store
// opens unadopted, has its zero records carried across and its retired
// kinds swept in the background, and its adoption counts again.
// Version 11 keys are those of version 10. A leased root records its lease,
// and the lease record keeps the expiry in place of an index of the roots
// by expiry, so a version 7 to 10 store has its leased roots carried onto
// leases that keep their expiries, and a version 10 store keeps its liveness
// state.
// Version 12 keys are those of version 11. A park while Open records a
// released key and gives its children their downs, so a build whose sweep
// gives them again refuses the store, and a version 11 store is stamped.
// Version 13 adds held-only child sidecars, Foreign/peer-held/pending records,
// a hole namer index, and a single-transaction write-off (FormatHeld).
// FormatReadable remains 12 until Land, RecoverPending, OwePass, and
// CopyReachable are wired for format 13 opens.
const FormatVersion = 12

// FormatReadable is the highest store format version this binary can open and
// serve. Stores at FormatVersion through FormatReadable are accepted; stores
// above FormatReadable are refused.
const FormatReadable = 13

// FormatHeld is the store format version for format 13 held-edge records.
const FormatHeld = 13

// formatVersionKey holds the key holding the store's format version.
var formatVersionKey = []byte("format")

// KVKey is the key/value key generator.
type KVKey struct {
	conf *Config
}

// NewKVKey builds a new KV key generator from a config.
// Can pass nil to use the default config.
func NewKVKey(conf *Config) (*KVKey, error) {
	if conf == nil {
		conf = DefaultConfig()
	} else {
		if err := conf.Validate(); err != nil {
			return nil, err
		}
	}

	return &KVKey{conf: conf}, nil
}

// NewDefaultKVKey constructs a KVKey with a default config.
func NewDefaultKVKey() *KVKey {
	return &KVKey{conf: DefaultConfig()}
}

// GetBlockFullPrefix returns the prefix for all blocks.
func (k *KVKey) GetBlockFullPrefix() []byte {
	return bytes.Join([][]byte{
		k.conf.GetPrefix(),
		k.conf.GetBlockPrefix(),
	}, nil)
}

// GetBlockKey returns the key for the given block.
func (k *KVKey) GetBlockKey(refMarshalKey []byte) []byte {
	return bytes.Join([][]byte{
		k.conf.GetPrefix(),
		k.conf.GetBlockPrefix(),
		refMarshalKey,
	}, nil)
}

// GetFormatVersionKey returns the key holding the store's format version.
func (k *KVKey) GetFormatVersionKey() []byte {
	return bytes.Join([][]byte{
		k.conf.GetPrefix(),
		formatVersionKey,
	}, nil)
}

// MarshalFormatVersion encodes a format version as the value of the format
// version key.
func MarshalFormatVersion(version uint64) []byte {
	return strconv.AppendUint(nil, version, 10)
}

// ParseFormatVersion decodes the value of the format version key.
func ParseFormatVersion(data []byte) (uint64, error) {
	return strconv.ParseUint(string(data), 10, 64)
}

// GetBucketConfigFullPrefix returns the prefix for all bucket configs.
func (k *KVKey) GetBucketConfigFullPrefix() []byte {
	return bytes.Join([][]byte{
		k.conf.GetPrefix(),
		k.conf.GetBucketConfigPrefix(),
	}, nil)
}

// GetBucketConfigKey returns the key for the given id.
func (k *KVKey) GetBucketConfigKey(id string) []byte {
	return bytes.Join([][]byte{
		k.conf.GetPrefix(),
		k.conf.GetBucketConfigPrefix(),
		[]byte(id),
	}, nil)
}

// GetPeerPrivKey returns the key to use for the peer private key.
func (k *KVKey) GetPeerPrivKey() []byte {
	return bytes.Join([][]byte{
		k.conf.GetPrefix(),
		k.conf.GetPeerPrivKey(),
	}, nil)
}

// GetObjectStoreFullPrefix returns the prefix for all object stores.
func (k *KVKey) GetObjectStoreFullPrefix() []byte {
	return bytes.Join([][]byte{
		k.conf.GetPrefix(),
		k.conf.GetObjectStorePrefix(),
	}, nil)
}

// GetObjectStorePrefixByID returns the prefix to use for an object store with an id.
func (k *KVKey) GetObjectStorePrefixByID(objStoreID string) []byte {
	return bytes.Join([][]byte{
		k.conf.GetPrefix(),
		k.conf.GetObjectStorePrefix(),
		[]byte(objStoreID),
		[]byte("/"),
	}, nil)
}
