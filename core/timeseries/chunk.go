package timeseries

import (
	"github.com/pkg/errors"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// Decode returns the chunk's samples as a chunkenc chunk. It returns
// ErrUnknownEncoding for an encoding this version cannot read.
func (c *Chunk) Decode() (chunkenc.Chunk, error) {
	if c.GetEncoding() != ChunkEncoding_CHUNK_ENCODING_XOR {
		return nil, errors.Wrapf(ErrUnknownEncoding, "encoding %v", c.GetEncoding())
	}
	chunk, err := chunkenc.FromData(chunkenc.EncXOR, c.GetData())
	if err != nil {
		return nil, errors.Wrap(err, "decode chunk")
	}
	return chunk, nil
}
