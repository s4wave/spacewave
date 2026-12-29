//go:build !goscript

package kvtx_block_okra

import (
	"encoding/binary"
	"hash"
	"math"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash/sha256"
)

// okraHasher pairs a reusable SHA-256 hasher with a scratch digest buffer so
// finishing a hash avoids allocating a full 32-byte slice on the heap.
type okraHasher struct {
	// h is the pooled SHA-256 hash state.
	h hash.Hash
	// sum receives the full SHA-256 digest before truncating to HashSize.
	sum [sha256.Size]byte
}

var okraHasherPool = sync.Pool{
	New: func() any {
		return &okraHasher{h: sha256.New()}
	},
}

func borrowOkraHasher() *okraHasher {
	oh := okraHasherPool.Get().(*okraHasher)
	oh.h.Reset()
	return oh
}

func releaseOkraHasher(oh *okraHasher) {
	oh.h.Reset()
	okraHasherPool.Put(oh)
}

func finishOkraHash(oh *okraHasher) []byte {
	digest := oh.h.Sum(oh.sum[:0])
	out := make([]byte, HashSize)
	copy(out, digest[:HashSize])
	return out
}

func okraDigest(parts ...[]byte) ([]byte, error) {
	// Borrow a hasher for the Okra digest and release it after use.
	oh := borrowOkraHasher()
	defer releaseOkraHasher(oh)

	// Hash each digest part in the supplied order.
	for _, part := range parts {
		if _, err := oh.h.Write(part); err != nil {
			return nil, err
		}
	}
	return finishOkraHash(oh), nil
}

func hashKeyValue(key, value []byte) ([]byte, error) {
	// Require key and value lengths that fit the Okra hash framing.
	if uint64(len(key)) > math.MaxUint32 || uint64(len(value)) > math.MaxUint32 {
		return nil, errors.New("okra hash input exceeds uint32 length")
	}

	// Borrow a hasher and encode the length-prefixed key.
	var size [4]byte
	oh := borrowOkraHasher()
	defer releaseOkraHasher(oh)
	binary.BigEndian.PutUint32(size[:], uint32(len(key))) //nolint:gosec // hashKeyValue checks the key length against the uint32 framing field.
	if _, err := oh.h.Write(size[:]); err != nil {
		return nil, err
	}
	if _, err := oh.h.Write(key); err != nil {
		return nil, err
	}

	// Encode the length-prefixed value after the key.
	binary.BigEndian.PutUint32(size[:], uint32(len(value))) //nolint:gosec // hashKeyValue checks the value length against the uint32 framing field.
	if _, err := oh.h.Write(size[:]); err != nil {
		return nil, err
	}
	if _, err := oh.h.Write(value); err != nil {
		return nil, err
	}
	return finishOkraHash(oh), nil
}

func hashLeaf(key []byte, valueRef *block.BlockRef, valueIsBlob bool) ([]byte, error) {
	// Encode the leaf value reference for hashing.
	var refData []byte
	var err error
	if valueRef != nil {
		// The key is the ref's identity: a transform id is not part of it,
		// so a stamped ref hashes as the stored one.
		refData, err = valueRef.MarshalKey()
		if err != nil {
			return nil, err
		}
	}

	// Hash the key with its value reference and blob marker.
	valueData := make([]byte, 1+len(refData))
	if valueIsBlob {
		valueData[0] = 1
	}
	copy(valueData[1:], refData)
	return hashKeyValue(key, valueData)
}

func hashEntryRange(entries []*Entry) ([]byte, error) {
	// Borrow a hasher for the entry range and release it after use.
	oh := borrowOkraHasher()
	defer releaseOkraHasher(oh)

	// Hash the entry hashes in their page order.
	for _, ent := range entries {
		if _, err := oh.h.Write(ent.GetHash()); err != nil {
			return nil, err
		}
	}
	return finishOkraHash(oh), nil
}

func hashPage(page *Page) ([]byte, error) {
	// Borrow a hasher and encode the page level.
	oh := borrowOkraHasher()
	defer releaseOkraHasher(oh)
	var buf [8]byte
	binary.BigEndian.PutUint32(buf[:4], page.GetLevel())
	if _, err := oh.h.Write(buf[:4]); err != nil {
		return nil, err
	}

	// Encode whether the page begins with the anchor entry.
	if page.GetStartsAtAnchor() {
		buf[0] = 1
	} else {
		buf[0] = 0
	}
	if _, err := oh.h.Write(buf[:1]); err != nil {
		return nil, err
	}

	// Encode the length-prefixed lower and upper page bounds.
	for _, part := range [][]byte{page.GetLowerBound(), page.GetUpperBound()} {
		if uint64(len(part)) > math.MaxUint32 {
			return nil, errors.New("okra page bound exceeds uint32 length")
		}
		binary.BigEndian.PutUint32(buf[:4], uint32(len(part))) //nolint:gosec // the preceding MaxUint32 check protects the page-bound framing field.
		if _, err := oh.h.Write(buf[:4]); err != nil {
			return nil, err
		}
		if _, err := oh.h.Write(part); err != nil {
			return nil, err
		}
	}

	// Encode the total number of keys covered by the page.
	binary.BigEndian.PutUint64(buf[:], page.GetSize())
	if _, err := oh.h.Write(buf[:]); err != nil {
		return nil, err
	}

	// Encode each page entry in its stored order.
	for _, ent := range page.GetEntries() {
		// Encode the page entry anchor marker.
		if ent.GetAnchor() {
			buf[0] = 1
		} else {
			buf[0] = 0
		}
		if _, err := oh.h.Write(buf[:1]); err != nil {
			return nil, err
		}

		// Encode the entry key and hash with a bounded key length.
		if uint64(len(ent.GetKey())) > math.MaxUint32 {
			return nil, errors.New("okra entry key exceeds uint32 length")
		}
		binary.BigEndian.PutUint32(buf[:4], uint32(len(ent.GetKey()))) //nolint:gosec // the preceding MaxUint32 check protects the entry-key framing field.
		if _, err := oh.h.Write(buf[:4]); err != nil {
			return nil, err
		}
		if _, err := oh.h.Write(ent.GetKey()); err != nil {
			return nil, err
		}
		if _, err := oh.h.Write(ent.GetHash()); err != nil {
			return nil, err
		}

		// Encode the number of keys covered by the entry.
		binary.BigEndian.PutUint64(buf[:], ent.GetSize())
		if _, err := oh.h.Write(buf[:]); err != nil {
			return nil, err
		}
	}
	return finishOkraHash(oh), nil
}

func isBoundary(nodeHash []byte) bool {
	if len(nodeHash) < 4 {
		return false
	}
	limit := (uint64(1) << 32) / FanoutDegree
	return uint64(binary.BigEndian.Uint32(nodeHash[:4])) < limit
}
