package transform_snappy

import (
	"github.com/klauspost/compress/snappy"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
)

// Snappy is the Snappy compression step.
type Snappy struct{}

// NewSnappy constructs the snappy step.
func NewSnappy(c *Config) (*Snappy, error) {
	return &Snappy{}, nil
}

// EncodeBlock encodes the block according to the config.
// May reuse the same byte slice if possible.
func (s *Snappy) EncodeBlock(data []byte) ([]byte, error) {
	return snappy.Encode(nil, data), nil
}

// DecodeBlock decodes the block according to the config.
// May reuse the same byte slice if possible.
func (s *Snappy) DecodeBlock(data []byte) ([]byte, error) {
	return snappy.Decode(nil, data)
}

// ReadOnlyEncodeBlock reports that snappy encoding never modifies its input slice.
func (s *Snappy) ReadOnlyEncodeBlock() bool { return true }

// _ is a type assertion
var (
	_ block_transform.Step               = (*Snappy)(nil)
	_ block_transform.ReadOnlyEncodeStep = (*Snappy)(nil)
)
