package block_store_rpc_server

import (
	"context"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/net/hash"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

// rpcTestPutOpts are the put options used for blocks written by these tests.
var rpcTestPutOpts = &block.PutOpts{HashType: hash.HashType_HashType_BLAKE3, RefsKnown: true}

// rpcTestServer is a block store RPC server over a testbed holding one sample block.
type rpcTestServer struct {
	tb        *testbed.Testbed
	sampleRef *block.BlockRef
	serviceID string
}

// newRpcTestServer starts a testbed and the RPC server with the given write switch and server ID filter.
func newRpcTestServer(t *testing.T, write bool, serverIdRe string) *rpcTestServer {
	// Start the testbed that owns the underlying store.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Cleanup(tb.Release)

	// Store the sample block the read and remove cases target.
	sampleRef, _, err := tb.Volume.PutBlock(ctx, []byte("sample block"), rpcTestPutOpts)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Serve the block store with the config under test.
	serviceID := block_rpc.SRPCBlockStoreServiceID
	ctrl := NewController(tb.Bus, &Config{
		BlockStoreId: tb.Volume.GetID(),
		Write:        write,
		ServiceId:    serviceID,
		ServerIdRe:   serverIdRe,
	})
	rel, err := tb.Bus.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Cleanup(rel)

	return &rpcTestServer{tb: tb, sampleRef: sampleRef, serviceID: serviceID}
}

// client returns a block store RPC client that reaches the server as serverID.
func (s *rpcTestServer) client(serverID string) block_rpc.SRPCBlockStoreClient {
	server := srpc.NewServer(bifrost_rpc.NewInvoker(s.tb.Bus, serverID, false))
	return block_rpc.NewSRPCBlockStoreClientWithServiceID(srpc.NewClient(srpc.NewServerPipe(server)), s.serviceID)
}

// exists reports whether the underlying store holds ref.
func (s *rpcTestServer) exists(t *testing.T, ref *block.BlockRef) bool {
	ok, err := s.tb.Volume.GetBlockExists(context.Background(), ref)
	if err != nil {
		t.Fatal(err.Error())
	}
	return ok
}

// assertRpcReads checks that the read endpoints find ref.
func assertRpcReads(t *testing.T, cl block_rpc.SRPCBlockStoreClient, ref *block.BlockRef) {
	// Fetch the block body.
	ctx := context.Background()
	getResp, err := cl.GetBlock(ctx, &block_rpc.GetBlockRequest{Ref: ref})
	if err != nil || getResp.GetError() != "" || !getResp.GetExists() {
		t.Fatalf("GetBlock exists=%v resp_err=%q err=%v", getResp.GetExists(), getResp.GetError(), err)
	}

	// Stat the block.
	statResp, err := cl.StatBlock(ctx, &block_rpc.StatBlockRequest{Ref: ref})
	if err != nil || statResp.GetError() != "" || !statResp.GetExists() {
		t.Fatalf("StatBlock exists=%v resp_err=%q err=%v", statResp.GetExists(), statResp.GetError(), err)
	}

	// Check the block exists.
	existsResp, err := cl.GetBlockExists(ctx, &block_rpc.GetBlockExistsRequest{Ref: ref})
	if err != nil || existsResp.GetError() != "" || !existsResp.GetExists() {
		t.Fatalf("GetBlockExists exists=%v resp_err=%q err=%v", existsResp.GetExists(), existsResp.GetError(), err)
	}
}

// TestRPCServerWriteSwitch checks that PutBlock, PutBlockBatch and RmBlock are
// refused server-side unless write is set, and that reads always work.
func TestRPCServerWriteSwitch(t *testing.T) {
	for _, write := range []bool{false, true} {
		t.Run(map[bool]string{false: "read-only", true: "write"}[write], func(t *testing.T) {
			// Start the server and prepare the blocks the writes would add.
			ctx := context.Background()
			srv := newRpcTestServer(t, write, "")
			cl := srv.client("test-server")
			putData := []byte("put block")
			putRef, err := block.BuildBlockRef(putData, rpcTestPutOpts)
			if err != nil {
				t.Fatal(err.Error())
			}
			batchData := []byte("batch block")
			batchRef, err := block.BuildBlockRef(batchData, rpcTestPutOpts)
			if err != nil {
				t.Fatal(err.Error())
			}

			// Reads work regardless of the write switch.
			assertRpcReads(t, cl, srv.sampleRef)

			// Issue each mutating call.
			putResp, err := cl.PutBlock(ctx, &block_rpc.PutBlockRequest{Data: putData, PutOpts: rpcTestPutOpts})
			if err != nil {
				t.Fatal(err.Error())
			}
			batchResp, err := cl.PutBlockBatch(ctx, &block_rpc.PutBlockBatchRequest{
				Entries: []*block_rpc.PutBlockBatchEntry{{Ref: batchRef, Data: batchData, RefsKnown: true}},
			})
			if err != nil {
				t.Fatal(err.Error())
			}
			rmResp, err := cl.RmBlock(ctx, &block_rpc.RmBlockRequest{Ref: srv.sampleRef})
			if err != nil {
				t.Fatal(err.Error())
			}

			// Write enabled: every call succeeds and the store changes.
			if write {
				if putResp.GetError() != "" || batchResp.GetError() != "" || rmResp.GetError() != "" {
					t.Fatalf("writes failed: put=%q batch=%q rm=%q", putResp.GetError(), batchResp.GetError(), rmResp.GetError())
				}
				if !srv.exists(t, putRef) || !srv.exists(t, batchRef) {
					t.Fatal("expected written blocks in the store")
				}
				if srv.exists(t, srv.sampleRef) {
					t.Fatal("expected RmBlock to remove the sample block")
				}
				return
			}

			// Write disabled: every call is refused and the store is unchanged.
			for name, msg := range map[string]string{"PutBlock": putResp.GetError(), "PutBlockBatch": batchResp.GetError(), "RmBlock": rmResp.GetError()} {
				if msg != tx.ErrNotWrite.Error() {
					t.Fatalf("%s error = %q, want %q", name, msg, tx.ErrNotWrite.Error())
				}
			}
			if srv.exists(t, putRef) || srv.exists(t, batchRef) {
				t.Fatal("refused writes mutated the store")
			}
			if !srv.exists(t, srv.sampleRef) {
				t.Fatal("refused RmBlock removed the sample block")
			}
		})
	}
}

// TestRPCServerIdRe checks that the server only answers for server IDs matching server_id_re.
func TestRPCServerIdRe(t *testing.T) {
	// Start a server that accepts only server IDs with the allowed- prefix.
	ctx := context.Background()
	srv := newRpcTestServer(t, false, "^allowed-")

	// A matching server ID reaches the block store.
	resp, err := srv.client("allowed-1").GetBlockExists(ctx, &block_rpc.GetBlockExistsRequest{Ref: srv.sampleRef})
	if err != nil || !resp.GetExists() {
		t.Fatalf("allowed server exists=%v err=%v", resp.GetExists(), err)
	}

	// A non-matching server ID finds no service.
	if _, err := srv.client("other-1").GetBlockExists(ctx, &block_rpc.GetBlockExistsRequest{Ref: srv.sampleRef}); err == nil {
		t.Fatal("expected the excluded server ID to be refused")
	}
}
