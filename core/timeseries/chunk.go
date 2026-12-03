//go:build !goscript

package timeseries

import (
	"github.com/pkg/errors"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// Samples is a decoded chunk: an iterator source over its samples in time
// order.
type Samples interface {
	// Iterator returns an iterator over the samples, reusing it if possible.
	Iterator(it chunkenc.Iterator) chunkenc.Iterator
}

// Decode returns the chunk's samples and the encoding that re-appends them
// unchanged. A fitted chunk's samples are its knots. Decode returns
// ErrUnknownEncoding for an encoding this version cannot read.
func (c *Chunk) Decode() (Samples, Encoding, error) {
	switch c.GetEncoding() {
	case ChunkEncoding_CHUNK_ENCODING_XOR:
		chunk, err := chunkenc.FromData(chunkenc.EncXOR, c.GetData())
		if err != nil {
			return nil, Encoding{}, errors.Wrap(err, "decode chunk")
		}
		return chunk, Encoding{}, nil
	case ChunkEncoding_CHUNK_ENCODING_FITTED:
		chunk, err := decodeFitted(c)
		if err != nil {
			return nil, Encoding{}, err
		}
		return chunk, chunk.encoding(), nil
	default:
		return nil, Encoding{}, errors.Wrapf(ErrUnknownEncoding, "encoding %v", c.GetEncoding())
	}
}
