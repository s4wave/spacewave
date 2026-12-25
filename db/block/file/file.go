package file

import (
	"bytes"
	"context"
	"io"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/sbset"
)

// UnmarshalFile unmarshals the File block.
// Returns nil, nil if empty.
func UnmarshalFile(ctx context.Context, bcs *block.Cursor) (*File, error) {
	return block.UnmarshalBlock[File](ctx, bcs)
}

// FetchToBuffer fetches a full File to a buffer.
func FetchToBuffer(ctx context.Context, bcs *block.Cursor, buf *bytes.Buffer) error {
	// Load the file root and skip fetching an empty file.
	root, err := block.UnmarshalBlock[File](ctx, bcs)
	if err != nil {
		return err
	}
	if root.GetTotalSize() == 0 {
		// empty file
		return nil
	}

	// Fetch an un-ranged file directly from its root blob.
	rootRanges := root.GetRanges()
	if len(rootRanges) == 0 {
		rootBlob := root.GetRootBlob()
		bcs.SetBlock(rootBlob, true)
		return blob.FetchToBuffer(ctx, bcs, buf)
	}

	// Open a file reader that resolves ranges and sparse spans.
	rseeker := NewHandle(ctx, bcs, root)
	defer rseeker.Close()

	// Copy the resolved file contents into the caller buffer.
	_, err = io.Copy(buf, rseeker)
	return err
}

// FetchToBytes fetches to a bytes slice.
func FetchToBytes(ctx context.Context, bcs *block.Cursor) ([]byte, error) {
	var buf bytes.Buffer
	if err := FetchToBuffer(ctx, bcs, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// IsNil returns if the object is nil.
func (f *File) IsNil() bool {
	return f == nil
}

// Validate cursorily validates the file object.
func (f *File) Validate() error {
	if err := f.GetRootBlob().Validate(); err != nil {
		return errors.Wrap(err, "root_blob")
	}
	if len(f.GetRanges()) != 0 {
		if f.GetRootBlob().GetTotalSize() != 0 {
			return errors.New("expected root_blob to be empty if ranges are set")
		}
	}
	for i, r := range f.GetRanges() {
		if r.GetLength() == 0 {
			return errors.Errorf("range with zero length is invalid: %d", i)
		}
		if !r.GetRef().GetEmpty() {
			if err := r.GetRef().Validate(false); err != nil {
				return errors.Wrapf(err, "ranges[%d]", i)
			}
		}
	}
	return nil
}

// ApplySubBlock applies a sub-block change with a field id.
func (f *File) ApplySubBlock(id uint32, next block.SubBlock) error {
	var ok bool
	switch id {
	case 2:
		f.RootBlob, ok = next.(*blob.Blob)
		if !ok {
			return block.ErrUnexpectedType
		}
	case 4:
		// no-op for ranges set.
	}
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (f *File) GetSubBlocks() map[uint32]block.SubBlock {
	// Collect the file root blob and range set for block traversal.
	if f == nil {
		return nil
	}
	m := make(map[uint32]block.SubBlock)
	m[2] = f.GetRootBlob()
	m[4] = sbset.NewSubBlockSet(&f.Ranges, nil)
	return m
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (f *File) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	switch id {
	case 2:
		return func(create bool) block.SubBlock {
			v := f.RootBlob
			if create && v == nil {
				v = &blob.Blob{}
				f.RootBlob = v
			}
			return v
		}
	case 4:
		return func(create bool) block.SubBlock {
			return sbset.NewSubBlockSet(&f.Ranges, nil)
		}
	}
	return nil
}

// _ is a type assertion
var (
	_ block.Block              = (*File)(nil)
	_ block.BlockWithSubBlocks = (*File)(nil)
)
