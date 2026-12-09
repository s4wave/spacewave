package block_mock

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/sirupsen/logrus"
)

// TestTransaction tests the basic transaction mechanics.
func TestTransaction(t *testing.T) {
	// Start a testbed with debug logging.
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tb.Release()

	// Use the testbed volume.
	vol := tb.Volume
	volID := vol.GetID()

	// Store the bucket config on the volume.
	bucketID := "test-bucket-1"
	_, _, bc, err := vol.ApplyBucketConfig(ctx, &bucket.Config{
		Id:  bucketID,
		Rev: 1,
	})
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Log(volID)
	_ = bc

	// Open a read-write handle to the bucket.
	bk, bhRel, err := bucket_lookup.StartBucketRWOperation(
		ctx,
		tb.Bus,
		&bucket.BucketOpArgs{
			BucketId: bucketID,
			VolumeId: volID,
		},
	)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer bhRel()

	// Store the example block and a root block whose sub-block points to it.
	var rootBlock *block.BlockRef
	if err := func() (err error) {
		// Put the example block, then the root that references it.
		rb := &Root{}
		rb.ExampleSubBlock = &SubBlock{}
		ex := &Example{Msg: "hello world"}
		rb.ExampleSubBlock.ExamplePtr, _, err = block.PutBlock(ctx, bk, ex)
		if err != nil {
			return
		}
		rootBlock, _, err = block.PutBlock(ctx, bk, rb)
		return
	}(); err != nil {
		t.Fatal(err.Error())
	}

	// Open a transaction at the root block and fetch its data.
	t.Logf("root block: %s", rootBlock.MarshalString())
	tr, cr := block.NewTransaction(bk, nil, rootBlock, nil)
	data, found, err := cr.Fetch(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Logf("data fetched: found (%v): %x", found, data)

	// Decode the root and check that it carries the sub-block.
	nri, err := cr.Unmarshal(
		ctx,
		func() block.Block {
			return &Root{}
		},
	)
	if err != nil {
		t.Fatal(err.Error())
	}
	nr := nri.(*Root)
	if nr.GetExampleSubBlock().SizeVT() == 0 {
		t.Fail()
	}

	// Decode the sub-block.
	sbPtr := cr.FollowSubBlock(1)
	sbi, err := sbPtr.Unmarshal(ctx, nil)
	if err != nil {
		t.Fatal(err.Error())
	}
	sb := sbi.(*SubBlock)

	// Follow the sub-block's pointer to the example block and check its message.
	cptr := sbPtr.FollowRef(1, sb.GetExamplePtr())
	exi, err := cptr.Unmarshal(
		ctx,
		func() block.Block {
			return &Example{}
		},
	)
	if err != nil {
		t.Fatal(err.Error())
	}
	ex := exi.(*Example)
	_ = tr
	t.Logf("got data from pointer block: %s", ex.GetMsg())
	if ex.GetMsg() != "hello world" {
		t.FailNow()
	}

	// Change the example message and write the transaction.
	ex.Msg = "test data"
	cptr.SetBlock(ex, true)
	blockRef, _, err := tr.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Logf(
		"block put: %s",
		blockRef.MarshalString(),
	)

	// Read the written root in a new transaction.
	_, ncr := block.NewTransaction(
		bk,
		nil,
		blockRef,
		nil,
	)
	ri, err := ncr.Unmarshal(ctx, NewRootBlock)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Follow the new root to the example block and check the changed message.
	sbcr := ncr.FollowSubBlock(1)
	nncr := sbcr.FollowRef(1, ri.(*Root).GetExampleSubBlock().GetExamplePtr())
	eei, err := nncr.Unmarshal(ctx, func() block.Block { return &Example{} })
	if err != nil {
		t.Fatal(err.Error())
	}
	if eei.(*Example).GetMsg() != "test data" {
		t.FailNow()
	}
	t.Log("read written data correctly")

	// Open another transaction at the written root.
	_, cr = block.NewTransaction(bk, nil, blockRef, nil)
	ri, err = cr.Unmarshal(ctx, NewRootBlock)
	if err != nil {
		t.Fatal(err.Error())
	}
	_ = ri

	// Reference the sub-block from a new detached block.
	sbcr = cr.FollowSubBlock(1)
	ncr = cr.Detach(false)
	ncr.SetBlock(NewSubBlockBlock, false)
	ncr.SetRef(1, sbcr)

	// Expect the sub-block to be unlinked from the block.
	if sbcr.IsSubBlock() {
		t.Fail()
	}
}
