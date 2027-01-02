package blob

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/util/rcompare"
)

// CompareBlobs compares the contents of two blobs for equality.
func CompareBlobs(ctx context.Context, bcs1, bcs2 *block.Cursor) (bool, error) {
	// Load both blob roots before comparing their metadata.
	bl1, err := UnmarshalBlob(ctx, bcs1)
	if err != nil {
		return false, err
	}
	bl2, err := UnmarshalBlob(ctx, bcs2)
	if err != nil {
		return false, err
	}

	// Resolve equality from blob lengths and identical metadata when possible.
	if bl1.GetTotalSize() != bl2.GetTotalSize() {
		return false, nil
	}
	if bl1 == bl2 || bl1.EqualVT(bl2) {
		return true, nil
	}

	// Compare the blob contents.
	r1, err := NewReader(ctx, bcs1)
	if err != nil {
		return false, err
	}
	defer r1.Close()
	r2, err := NewReader(ctx, bcs2)
	if err != nil {
		return false, err
	}
	defer r2.Close()
	return rcompare.CompareReadersEqual(r1, r2)
}
