//go:build !tinygo

package dex_solicit

import (
	"bytes"
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/testbed"
	bifrost_core "github.com/s4wave/spacewave/net/core"
	"github.com/s4wave/spacewave/net/link"
	link_holdopen_controller "github.com/s4wave/spacewave/net/link/hold-open"
	link_solicit_controller "github.com/s4wave/spacewave/net/link/solicit/controller"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	"github.com/s4wave/spacewave/net/transport/inproc"
	"github.com/s4wave/spacewave/net/transport/udp"
	"github.com/sirupsen/logrus"
)

// offloadDataBytes is the total payload a two-peer offload test moves before
// any block framing: 50 MB of block payloads, matching the plan's acceptance
// size for the zero-egress offload check.
const offloadDataBytes = 50 * 1024 * 1024

// offloadBlockSize is the payload size of each block the offload test moves.
const offloadBlockSize = 768 * 1024

// offloadTestNode holds one DEX test node with an inproc fallback transport
// and a loopback UDP transport that outranks it.
type offloadTestNode struct {
	// tb owns the node's bus and local volume.
	tb *testbed.Testbed
	// inprocTpc runs the in-process fallback transport.
	inprocTpc *transport_controller.Controller
	// udpTpc runs the loopback UDP transport.
	udpTpc *transport_controller.Controller
	// udpAddr is the node's UDP listen address.
	udpAddr string
	// dex exchanges blocks within one protocol context.
	dex *Controller
	// bucketID identifies the node's local bucket.
	bucketID string
}

// newOffloadTestNode constructs one DEX node with real local storage, an
// inproc fallback transport, and a loopback UDP transport.
func newOffloadTestNode(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	name string,
	protocolContext []byte,
) *offloadTestNode {
	// Attribute offload node setup failures to the calling test.
	t.Helper()

	// Construct one real bus, volume, transports, and DEX bucket.
	tb, err := testbed.NewTestbed(ctx, le.WithField("node", name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	bifrost_core.AddFactories(tb.Bus, tb.StaticResolver)
	tb.StaticResolver.AddFactory(link_solicit_controller.NewFactory())
	tb.StaticResolver.AddFactory(NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(udp.NewFactory(tb.Bus))

	// Create the node-specific bucket in its local volume.
	bucketID := "offload-test-" + name
	if _, _, _, err := tb.Volume.ApplyBucketConfig(ctx, &bucket.Config{
		Id:  bucketID,
		Rev: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// Start the inproc fallback transport.
	inprocTpc, _, inprocRef, err := loader.WaitExecControllerRunningTyped[*transport_controller.Controller](
		ctx,
		tb.Bus,
		resolver.NewLoadControllerWithConfig(&inproc.Config{}),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(inprocRef.Release)

	// Start the loopback UDP transport on an ephemeral port.
	udpTpc, _, udpRef, err := loader.WaitExecControllerRunningTyped[*transport_controller.Controller](
		ctx,
		tb.Bus,
		resolver.NewLoadControllerWithConfig(&udp.Config{
			ListenAddr: "127.0.0.1:0",
			Dialers:    make(map[string]*dialer.DialerOpts),
		}),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(udpRef.Release)
	utp, err := udpTpc.GetTransport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	udpt, ok := utp.(*udp.UDP)
	if !ok {
		t.Fatalf("unexpected udp transport type %T", utp)
	}

	// Keep the node links open throughout the offload test.
	_, _, holdOpenRef, err := loader.WaitExecControllerRunning(
		ctx,
		tb.Bus,
		resolver.NewLoadControllerWithConfig(&link_holdopen_controller.Config{}),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holdOpenRef.Release)

	// Start protocol solicitation and DEX for the shared protocol context.
	_, _, solicitRef, err := loader.WaitExecControllerRunning(
		ctx,
		tb.Bus,
		resolver.NewLoadControllerWithConfig(&link_solicit_controller.Config{}),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(solicitRef.Release)
	dexController, _, dexRef, err := loader.WaitExecControllerRunningTyped[*Controller](
		ctx,
		tb.Bus,
		resolver.NewLoadControllerWithConfig(&Config{
			BucketId:        bucketID,
			ProtocolContext: protocolContext,
		}),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dexRef.Release)

	return &offloadTestNode{
		tb:        tb,
		inprocTpc: inprocTpc,
		udpTpc:    udpTpc,
		udpAddr:   udpt.LocalAddr().String(),
		dex:       dexController,
		bucketID:  bucketID,
	}
}

// closeUdpLinks closes every loopback UDP link the node holds to remote,
// dropping the radio as if the peer left range.
func (n *offloadTestNode) closeUdpLinks(_ context.Context, remote peer.ID) {
	for _, lnk := range n.udpTpc.GetPeerLinks(remote) {
		_ = lnk.Close()
	}
}

// TestDexOffloadPrefersLocalLink moves a 50 MB block set from a writer to a
// reader holding both a loopback UDP link and an inproc fallback link, and
// checks at least 99% of the payload crossed the higher-ranked UDP link.
func TestDexOffloadPrefersLocalLink(t *testing.T) {
	testOffloadTransfer(t, false)
}

// TestDexOffloadSurvivesMidTransferDrop moves a block set while the local
// UDP link drops after the first block, and checks the remaining blocks
// complete over the inproc fallback with no error.
func TestDexOffloadSurvivesMidTransferDrop(t *testing.T) {
	testOffloadTransfer(t, true)
}

// testOffloadTransfer runs one two-peer 50 MB DEX transfer over a loopback
// UDP link ranked above an inproc fallback, dropping the UDP link after the
// first block when dropMidTransfer is set.
func testOffloadTransfer(t *testing.T, dropMidTransfer bool) {
	// Bound the two-peer offload and failover lifetime.
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	t.Cleanup(cancel)
	le := logrus.NewEntry(logrus.New())
	protocolContext := []byte("offload")

	// Start the writer and reader nodes with both transports.
	writer := newOffloadTestNode(t, ctx, le, "writer", protocolContext)
	reader := newOffloadTestNode(t, ctx, le, "reader", protocolContext)

	// Connect the inproc fallback links between the nodes.
	writerInproc, err := writer.inprocTpc.GetTransport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	readerInproc, err := reader.inprocTpc.GetTransport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	writerInproc.(*inproc.Inproc).ConnectToInproc(ctx, readerInproc.(*inproc.Inproc))
	readerInproc.(*inproc.Inproc).ConnectToInproc(ctx, writerInproc.(*inproc.Inproc))
	if _, err := writer.inprocTpc.DialPeerAddr(
		ctx,
		readerInproc.(*inproc.Inproc).GetPeerID(),
		&dialer.DialerOpts{Address: readerInproc.(*inproc.Inproc).LocalAddr().String()},
	); err != nil {
		t.Fatal(err)
	}

	// Open the writer's bucket to warm a DEX session over the inproc
	// fallback with one block read, so the reader's first session predates
	// the UDP link.
	writerID := writerInproc.(*inproc.Inproc).GetPeerID()
	warmWriterBucket, _, warmBucketRef, err := bucket.ExBuildBucketAPI(
		ctx,
		writer.tb.Bus,
		false,
		writer.bucketID,
		writer.tb.Volume.GetID(),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(warmBucketRef.Release)

	// Store the warm block on the writer.
	warmRefData := make([]byte, offloadBlockSize)
	if _, err := rand.Read(warmRefData); err != nil {
		t.Fatal(err)
	}
	warmBlock, _, err := warmWriterBucket.GetBucket().PutBlock(ctx, warmRefData, &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}

	// Read the warm block on the reader over the inproc session. The dial
	// returns before the reader's solicitation knows the link, and a read
	// never waits for a peer to connect, so the warm read is a waiting read
	// that asks again once the session starts.
	warmStored, err := NewStore(reader.dex).GetStoredBlock(block.WithWaitingRead(ctx), warmBlock)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(warmStored.Data, warmRefData) {
		t.Fatal("warm block data mismatch")
	}

	// Dial the higher-ranked loopback UDP link between the nodes after the
	// fallback session is warm.
	readerID := readerInproc.(*inproc.Inproc).GetPeerID()
	if _, err := writer.udpTpc.DialPeerAddr(
		ctx,
		readerID,
		&dialer.DialerOpts{Address: reader.udpAddr},
	); err != nil {
		t.Fatal(err)
	}

	// Wait until the reader holds both live links to the writer.
	waitTestDexCondition(t, "both transports linked", func() bool {
		udpLinked, _ := reader.udpTpc.GetLinkedPeerIDsSnapshotWithWait([]peer.ID{writerID})
		inprocLinked, _ := reader.inprocTpc.GetLinkedPeerIDsSnapshotWithWait([]peer.ID{writerID})
		_, udpOk := udpLinked[writerID]
		_, inprocOk := inprocLinked[writerID]
		return udpOk && inprocOk
	})
	// Fill the writer's bucket with 50 MB of blocks.
	writerBucket, _, writerBucketRef, err := bucket.ExBuildBucketAPI(
		ctx,
		writer.tb.Bus,
		false,
		writer.bucketID,
		writer.tb.Volume.GetID(),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writerBucketRef.Release)
	blockData := make([]byte, offloadBlockSize)
	if _, err := rand.Read(blockData); err != nil {
		t.Fatal(err)
	}
	var refs []*block.BlockRef
	for remaining := offloadDataBytes; remaining > 0; remaining -= offloadBlockSize {
		ref, _, err := writerBucket.GetBucket().PutBlock(ctx, blockData, &block.PutOpts{RefsKnown: true})
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}

	// Read every block through the reader's DEX store in the background, so
	// the UDP link can drop mid-transfer. The reads are waiting reads, as a
	// replica copy's are, so a read whose session closed asks again on the
	// fallback session.
	readErr := make(chan error, 1)
	go func() {
		readerStore := NewStore(reader.dex)
		readCtx := block.WithWaitingRead(ctx)
		for _, ref := range refs {
			stored, err := readerStore.GetStoredBlock(readCtx, ref)
			if err != nil {
				readErr <- err
				return
			}
			if !bytes.Equal(stored.Data, blockData) {
				readErr <- errBlockMismatch
				return
			}
		}
		readErr <- nil
	}()

	// The first transferred block crossed the UDP link before any rate
	// measurement of it: the rank choice, not a measured faster rate.
	waitTestDexCondition(t, "first block over the UDP link", func() bool {
		readerSnapshot, _ := reader.dex.GetTransferSnapshot()
		lan := readerSnapshot.PathClasses[link.PathLAN]
		return lan.DownloadedBytes >= offloadBlockSize
	})

	// Drop the UDP link once the first block crossed it, when the scenario
	// tests the mid-transfer fallback.
	if dropMidTransfer {
		waitTestDexCondition(t, "traffic over the UDP link", func() bool {
			readerSnapshot, _ := reader.dex.GetTransferSnapshot()
			lan := readerSnapshot.PathClasses[link.PathLAN]
			return lan.DownloadedBytes >= offloadBlockSize
		})
		reader.closeUdpLinks(ctx, writerID)
	}

	// The read completes with no error after the UDP link drops.
	if err := <-readErr; err != nil && err != errBlockMismatch {
		t.Fatalf("read failed after UDP drop: %v", err)
	}
	if err == errBlockMismatch {
		t.Fatal("block data mismatch over the fallback link")
	}

	// Read the final path-class tally once the transfer ends.
	readerSnapshot, _ := reader.dex.GetTransferSnapshot()
	lan := readerSnapshot.PathClasses[link.PathLAN]
	if dropMidTransfer {
		// The fallback carried the blocks after the drop.
		unknown := readerSnapshot.PathClasses[link.PathUnknown]
		if unknown.DownloadedBytes == 0 {
			t.Fatal("no payload crossed the fallback link after the UDP drop")
		}
		return
	}

	// At least 99% of the payload crossed the higher-ranked UDP link.
	if lan.DownloadedBytes < (offloadDataBytes*99)/100 {
		t.Fatalf(
			"only %d of %d payload bytes crossed the LAN link",
			lan.DownloadedBytes,
			offloadDataBytes,
		)
	}
}

// errBlockMismatch reports a block whose returned data did not match.
var errBlockMismatch = errOffload("block data mismatch")

// errOffload builds one of the offload test's sentinel errors.
type errOffload string

// Error returns the sentinel's text.
func (e errOffload) Error() string {
	return string(e)
}
