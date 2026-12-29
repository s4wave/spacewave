package transform_lz4

import (
	"bytes"
	"io"

	"github.com/pierrec/lz4/v4"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
)

// LZ4 is the LZ4 compression step.
type LZ4 struct {
	opts []lz4.Option
}

// NewLZ4 constructs the lz4 compress step.
func NewLZ4(c *Config) (*LZ4, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	opts := c.ToOptions()
	return &LZ4{opts: opts}, nil
}

// EncodeBlock encodes the block according to the config.
// May reuse the same byte slice if possible.
func (s *LZ4) EncodeBlock(data []byte) ([]byte, error) {
	// Prepare the LZ4 frame writer with the configured compression options.
	var buf bytes.Buffer
	buf.Grow(len(data))
	wr := lz4.NewWriter(&buf)
	if err := wr.Apply(s.opts...); err != nil {
		return nil, err
	}
	if err := wr.Apply(lz4.SizeOption(uint64(len(data)))); err != nil {
		return nil, err
	}

	// Compress the complete block into the LZ4 frame.
	_, err := wr.Write(data) // note: writes all of data in 1 call
	if err != nil {
		return nil, err
	}

	// Close writes the frame end mark, which readers require.
	if err := wr.Close(); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// DecodeBlock decodes the block according to the config.
// May reuse the same byte slice if possible.
func (s *LZ4) DecodeBlock(data []byte) ([]byte, error) {
	// Prepare the decoded block buffer from the compressed frame size.
	var buf bytes.Buffer
	buf.Grow(len(data))

	// Decode the LZ4 frame and propagate failures other than end of input.
	// note: reader does not accept any options.
	rd := lz4.NewReader(bytes.NewReader(data))
	_, err := rd.WriteTo(&buf)
	if err != nil && err != io.EOF {
		return nil, err
	}

	return buf.Bytes(), nil
}

// ReadOnlyEncodeBlock reports that lz4 encoding never modifies its input slice.
func (s *LZ4) ReadOnlyEncodeBlock() bool { return true }

// _ is a type assertion
var (
	_ block_transform.Step               = (*LZ4)(nil)
	_ block_transform.ReadOnlyEncodeStep = (*LZ4)(nil)
)
