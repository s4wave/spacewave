package byteslice

import (
	"github.com/s4wave/spacewave/db/block"
)

// ByteSlice is a byte slice sub-block.
type ByteSlice struct {
	alias block.AliasIdentityToken
	sl    *[]byte
}

// NewByteSlice constructs a new sub-block from a byte slice.
//
// If sl is nil, returns nil.
func NewByteSlice(sl *[]byte) *ByteSlice {
	if sl == nil {
		return nil
	}
	return &ByteSlice{sl: sl}
}

// NewByteSliceBlock constructs a new byte slice block.
func NewByteSliceBlock() block.Block {
	return &ByteSlice{}
}

// IsNil returns if the object is nil.
func (b *ByteSlice) IsNil() bool {
	return b == nil
}

// BlockAliasIdentity returns the in-memory alias token for ByteSlice.
func (b *ByteSlice) BlockAliasIdentity() *block.AliasIdentityToken {
	return &b.alias
}

// GetBytes returns the byte slice.
func (b *ByteSlice) GetBytes() []byte {
	if b.sl == nil {
		return nil
	}
	return *b.sl
}

// CloneBlock clones the byte slice block without sharing the backing slice.
func (b *ByteSlice) CloneBlock() (block.Block, error) {
	// Preserve an empty ByteSlice when no backing data exists.
	if b == nil || b.sl == nil {
		return &ByteSlice{}, nil
	}

	// Copy the ByteSlice data into an independent clone.
	sl := *b.sl
	clone := make([]byte, len(sl))
	copy(clone, sl)
	return &ByteSlice{sl: &clone}, nil
}

// MarshalVT marshals the block to binary.
// Marshaling the block to binary is the initial step, before transformations.
func (b *ByteSlice) MarshalVT() ([]byte, error) {
	// Encode an absent ByteSlice as empty block data.
	if b == nil || b.sl == nil {
		return nil, nil
	}

	// Return block data without sharing the ByteSlice backing storage.
	sl := *b.sl
	d := make([]byte, len(sl))
	copy(d, sl)
	return d, nil
}

// UnmarshalVT unmarshals the block to the object.
// Unmarshaling the block is the final step of decoding, after transformations.
func (b *ByteSlice) UnmarshalVT(data []byte) error {
	if b.sl != nil {
		*b.sl = data
	} else {
		m := make([]byte, len(data))
		copy(m, data)
		b.sl = &m
	}
	return nil
}

// _ is a type assertion
var (
	_ block.Block          = (*ByteSlice)(nil)
	_ block.BlockWithClone = (*ByteSlice)(nil)
	_ block.SubBlock       = (*ByteSlice)(nil)
)
