package file

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"testing"

	"github.com/aperturerobotics/util/prng"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/byteslice"
	"github.com/s4wave/spacewave/db/block/sbset"
	"github.com/s4wave/spacewave/db/block/traverse"
	bucket_mock "github.com/s4wave/spacewave/db/bucket/mock"
)

func TestBasicReader(t *testing.T) {
	// Prepare a file transaction containing one range of test bytes.
	ctx := context.Background()
	bkt := bucket_mock.NewMockBucket("test-basic-reader", nil)
	btx, bcs := block.NewTransaction(bkt, nil, nil, nil)
	testBuf := []byte("test data testing")
	rootFile := &File{
		TotalSize: uint64(len(testBuf)),
		Ranges: []*Range{{
			Start:  0,
			Length: uint64(len(testBuf)),
		}},
	}
	bcs.SetBlock(rootFile, true)

	// Build the blob referenced by the file range.
	rangeSet := sbset.NewSubBlockSet(&rootFile.Ranges, bcs.FollowSubBlock(4))
	_, r1cs := rangeSet.Get(0)
	r1cs = r1cs.FollowRef(4, nil)
	_, err := blob.BuildBlob(
		ctx,
		int64(len(testBuf)),
		bytes.NewReader(testBuf),
		r1cs,
		&blob.BuildBlobOpts{},
	)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Publish the ranged file fixture.
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Reopen the published file root for readback.
	// root index is eves[len(eves)-1]
	_, bcs = block.NewTransaction(bkt, nil, rootRef, nil)
	fi, err := block.UnmarshalBlock[File](ctx, bcs)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Read the ranged file through its handle.
	rdr := NewHandle(ctx, bcs, fi)
	defer rdr.Close()
	ob, err := io.ReadAll(rdr)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify the file reader returns the range contents.
	if !bytes.Equal(ob, testBuf) {
		t.Fatal("test buffer mismatch")
	}
}

func TestInlineRootBlobReader(t *testing.T) {
	// Build and publish a file with an inline root blob.
	ctx := context.Background()
	bkt := bucket_mock.NewMockBucket("test-basic-reader", nil)
	btx, bcs := block.NewTransaction(bkt, nil, nil, nil)
	testBuf := []byte("test data testing")
	rootFile := &File{
		TotalSize: uint64(len(testBuf)),
		RootBlob:  blob.NewRawBlob(testBuf),
	}
	bcs.SetBlock(rootFile, true)
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}

	// root index is eves[len(eves)-1]
	_, bcs = block.NewTransaction(bkt, nil, rootRef, nil)
	fi, err := block.UnmarshalBlock[File](ctx, bcs)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Read the inline file through its handle.
	rdr := NewHandle(ctx, bcs, fi)
	defer rdr.Close()
	ob, err := io.ReadAll(rdr)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify the file reader returns the inline blob contents.
	if !bytes.Equal(ob, testBuf) {
		t.Fatal("test buffer mismatch")
	}
}

func TestRangeBlobGenericTraversal(t *testing.T) {
	// Prepare a ranged file fixture for generic block traversal.
	ctx := context.Background()
	bkt := bucket_mock.NewMockBucket("test-range-blob-generic-traversal", nil)
	btx, bcs := block.NewTransaction(bkt, nil, nil, nil)
	testBuf := []byte("test data testing")
	rootFile := &File{
		TotalSize: uint64(len(testBuf)),
		Ranges: []*Range{{
			Start:  0,
			Length: uint64(len(testBuf)),
		}},
	}
	bcs.SetBlock(rootFile, true)

	// Build and publish the blob referenced by the file range.
	rangeSet := sbset.NewSubBlockSet(&rootFile.Ranges, bcs.FollowSubBlock(4))
	_, r1cs := rangeSet.Get(0)
	r1cs = r1cs.FollowRef(4, nil)
	_, err := blob.BuildBlob(ctx, int64(len(testBuf)), bytes.NewReader(testBuf), r1cs, nil)
	if err != nil {
		t.Fatal(err.Error())
	}
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Reopen the ranged file root for traversal.
	_, bcs = block.NewTransaction(bkt, nil, rootRef, nil)
	fi, err := block.UnmarshalBlock[File](ctx, bcs)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify generic traversal visits the range reference as a blob.
	var sawRangeBlob bool
	err = traverse.Visit(ctx, fi, bcs, func(loc *traverse.Location) error {
		if loc.Parent == nil {
			return nil
		}
		if _, ok := loc.Parent.Block.(*Range); !ok || loc.ParentRefID != 4 {
			return nil
		}
		switch loc.Block.(type) {
		case *blob.Blob:
			sawRangeBlob = true
		case *byteslice.ByteSlice:
			t.Fatalf("range ref traversed as byteslice")
		}
		return nil
	}, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	if !sawRangeBlob {
		t.Fatalf("generic traversal did not visit range ref as blob")
	}

	// Read the traversed file through its handle.
	rdr := NewHandle(ctx, bcs, fi)
	defer rdr.Close()
	ob, err := io.ReadAll(rdr)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify traversal preserves the file contents.
	if !bytes.Equal(ob, testBuf) {
		t.Fatal("test buffer mismatch")
	}
}

func TestRangeSparseGenericTraversal(t *testing.T) {
	// Build a file fixture with one sparse zero range.
	ctx := context.Background()
	bkt := bucket_mock.NewMockBucket("test-range-sparse-generic-traversal", nil)
	_, bcs := block.NewTransaction(bkt, nil, nil, nil)
	rootFile := &File{
		TotalSize: 4,
		Ranges: []*Range{{
			Start:  0,
			Length: 4,
		}},
	}
	bcs.SetBlock(rootFile, true)
	rangeSet := sbset.NewSubBlockSet(&rootFile.Ranges, bcs.FollowSubBlock(4))
	rangeSet.Get(0)
	fi := rootFile

	// Verify generic traversal skips the sparse range reference.
	err := traverse.Visit(ctx, fi, bcs, func(loc *traverse.Location) error {
		if loc.Parent == nil {
			return nil
		}
		if _, ok := loc.Parent.Block.(*Range); ok && loc.ParentRefID == 4 {
			t.Fatalf("generic traversal followed sparse empty range ref")
		}
		return nil
	}, false)
	if err != nil {
		t.Fatal(err.Error())
	}
}

/*
	TestlMultiRangeReader tests:
	   |r3| start=50 length=10
	  | r2 | start=40 length=40

| range 1 |
*/
func TestMultiRangeReader(t *testing.T) {
	// Open a file transaction for the overlapping range fixture.
	ctx := context.Background()
	bkt := bucket_mock.NewMockBucket("test-basic-reader", nil)
	btx, bcs := block.NewTransaction(bkt, nil, nil, nil)

	// Generate the contents of each overlapping file range.
	r1Data := make([]byte, 100)
	r2Data := make([]byte, 40)
	r3Data := make([]byte, 10)
	_, _ = rand.Read(r1Data)
	_, _ = rand.Read(r2Data)
	_, _ = rand.Read(r3Data)

	// Choose the overlap positions for the newer file ranges.
	r2Start := 40
	r3Start := 50

	// Compose the expected file bytes from the overlapping writes.
	expectedOutcome := make([]byte, 100)
	copy(expectedOutcome, r1Data)
	copy(expectedOutcome[r2Start:], r2Data)
	copy(expectedOutcome[r3Start:], r3Data)

	// Describe the file ranges in increasing write nonce order.
	rootFile := &File{
		TotalSize:  uint64(len(r1Data)),
		RangeNonce: 2,
		Ranges: []*Range{
			{
				Nonce:  0,
				Start:  0,
				Length: 100,
			},
			{
				Nonce:  1,
				Start:  uint64(r2Start), //nolint:gosec
				Length: uint64(len(r2Data)),
			},
			{
				Nonce:  2,
				Start:  uint64(r3Start), //nolint:gosec
				Length: uint64(len(r3Data)),
			},
		},
	}

	// Connect the range fixture to a blob builder.
	bcs.SetBlock(rootFile, true)
	rangeSet := sbset.NewSubBlockSet(&rootFile.Ranges, bcs.FollowSubBlock(4))
	buildRangeData := func(idx int, data []byte) {
		_, rncs := rangeSet.Get(idx)
		rncs = rncs.FollowRef(4, nil)
		_, err := blob.BuildBlob(
			ctx,
			int64(len(data)),
			bytes.NewReader(data),
			rncs,
			&blob.BuildBlobOpts{},
		)
		if err != nil {
			t.Fatal(err.Error())
		}
	}

	// Build the contents of each overlapping file range.
	buildRangeData(0, r1Data)
	buildRangeData(1, r2Data)
	buildRangeData(2, r3Data)

	// Publish the overlapping range fixture.
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Reopen the published file root for readback.
	// root index is eves[len(eves)-1]
	_, bcs = block.NewTransaction(bkt, nil, rootRef, nil)
	fi, err := block.UnmarshalBlock[File](ctx, bcs)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Read all overlapping ranges through the file handle.
	rdr := NewHandle(ctx, bcs, fi)
	defer rdr.Close()
	ob, err := io.ReadAll(rdr)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify readback chooses the newest range at each position.
	if !bytes.Equal(ob, expectedOutcome) {
		t.Fatalf(
			"test buffer mismatch\nob(%d): %v\nexpected: %v\nt1: %v\nt2: %v\nt3: %v",
			len(ob),
			ob,
			expectedOutcome,
			r1Data,
			r2Data,
			r3Data,
		)
	}
}

func TestOverlappingRangeReadResumesAfterHigherNonceSpan(t *testing.T) {
	// Open a transaction for concrete and sparse overlapping file ranges.
	ctx := context.Background()
	bkt := bucket_mock.NewMockBucket("test-overlap-reader-resumes", nil)
	btx, bcs := block.NewTransaction(bkt, nil, nil, nil)

	// Prepare the visible data and nonce order for the overlapping ranges.
	baseData := bytes.Repeat([]byte("b"), 32)
	lowerData := bytes.Repeat([]byte("l"), 20)
	higherData := []byte("HIGH")
	rootFile := &File{
		TotalSize:  32,
		RangeNonce: 4,
		Ranges: []*Range{
			{Nonce: 0, Start: 0, Length: uint64(len(baseData))},
			{Nonce: 1, Start: 8, Length: uint64(len(lowerData))},
			{Nonce: 2, Start: 12, Length: uint64(len(higherData))},
			{Nonce: 3, Start: 20, Length: 4},
		},
	}

	// Connect the overlapping range fixture to a blob builder.
	bcs.SetBlock(rootFile, true)
	rangeSet := sbset.NewSubBlockSet(&rootFile.Ranges, bcs.FollowSubBlock(4))
	buildRangeData := func(idx int, data []byte) {
		_, rncs := rangeSet.Get(idx)
		rncs = rncs.FollowRef(4, nil)
		_, err := blob.BuildBlob(
			ctx,
			int64(len(data)),
			bytes.NewReader(data),
			rncs,
			&blob.BuildBlobOpts{},
		)
		if err != nil {
			t.Fatal(err.Error())
		}
	}

	// Build the concrete blobs beneath the overlapping file ranges.
	buildRangeData(0, baseData)
	buildRangeData(1, lowerData)
	buildRangeData(2, higherData)

	// Publish the overlapping file fixture.
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Reopen the published file root for overlap readback.
	_, bcs = block.NewTransaction(bkt, nil, rootRef, nil)
	fi, err := block.UnmarshalBlock[File](ctx, bcs)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Open a file reader at the start of the highest-nonce span.
	rdr := NewHandle(ctx, bcs, fi)
	defer rdr.Close()
	if _, err := rdr.Seek(12, io.SeekStart); err != nil {
		t.Fatal(err.Error())
	}

	// Read across concrete and sparse overlap boundaries.
	got := make([]byte, 20)
	n, err := rdr.Read(got)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify the overlapping read fills the caller buffer.
	if n != len(got) {
		t.Fatalf("overlap read returned %d bytes, expected %d", n, len(got))
	}

	// Verify the reader resumes lower-nonce spans after newer spans end.
	want := append([]byte("HIGH"), bytes.Repeat([]byte("l"), 4)...)
	want = append(want, 0, 0, 0, 0)
	want = append(want, bytes.Repeat([]byte("l"), 4)...)
	want = append(want, bytes.Repeat([]byte("b"), 4)...)
	if !bytes.Equal(got, want) {
		t.Fatalf("overlap read mismatch\n got: %v\nwant: %v", got, want)
	}
}

// TestRandomReads tests random reads from a 1Mb file of random data.
func TestRandomReads(t *testing.T) {
	// Open a file transaction for random seek and read coverage.
	ctx := context.Background()
	bkt := bucket_mock.NewMockBucket("test-reader-random-reads", nil)
	btx, bcs := block.NewTransaction(bkt, nil, nil, nil)

	// Generate the random file contents used for readback comparisons.
	expectedData := make([]byte, 1e6)
	_, _ = rand.Read(expectedData)

	// Build the file from the random bytes.
	_, err := BuildFileWithBytes(ctx, bcs, expectedData, nil)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Publish the random file fixture.
	rootRef, bcs, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Decode the published random file root.
	fi, err := UnmarshalFile(ctx, bcs)
	if err != nil {
		t.Fatal(err.Error())
	}

	// sanity check: read entire file
	rdr := NewHandle(ctx, bcs, fi)
	ob, err := io.ReadAll(rdr)
	_ = rdr.Close()
	if err != nil {
		t.Fatal(err.Error())
	}
	if !bytes.Equal(ob, expectedData) {
		t.Fatal("expected data did not match read data")
	}

	// start from scratch: random reads
	_, bcs = block.NewTransaction(bkt, nil, rootRef, nil)
	fi, err = UnmarshalFile(ctx, bcs)
	if err != nil {
		t.Fatal(err.Error())
	}

	// test random reads
	rdr = NewHandle(ctx, bcs, fi)
	prand := prng.BuildSeededRand([]byte("random-reads"))
	_ = prand
	buf := make([]byte, 4096)
	for i := range 10000 {
		// get random location (fails)
		loc := int64(prand.Uint64() % uint64(len(expectedData))) //nolint:gosec
		// sequential: works perfectly
		// loc := int64(i * 4096)
		if int(loc) >= len(expectedData) {
			break
		}
		// read from that location
		seekPos, err := rdr.Seek(loc, io.SeekStart)
		if err == nil && seekPos != loc {
			err = errors.Errorf("asked to seek to %d but got %d", loc, seekPos)
		}
		if err != nil {
			t.Fatal(err.Error())
		}
		n, err := rdr.Read(buf)
		if err != nil {
			t.Fatal(err.Error())
		}
		readData := buf[:n]
		readExpected := expectedData[loc : int(loc)+n]
		if !bytes.Equal(readExpected, readData) {
			t.Fatalf("read incorrect data n(%d) @ %d: len(%d): %v... != expected %v...", i, loc, n, readData[:12], readExpected[:12])
		}
	}
}
