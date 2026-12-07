package block_rpc_client

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_rpc_server "github.com/s4wave/spacewave/db/block/rpc/server"
	"github.com/s4wave/spacewave/db/tx"
)

// testBlockStoreClient records feature and batch calls without a transport.
type testBlockStoreClient struct {
	features     block.StoreFeature
	featureCalls int
	batchEntries []*block_rpc.PutBlockBatchEntry
	batchHook    func(context.Context, *block_rpc.PutBlockBatchRequest) error
	// existing holds the data of blocks the remote store already has.
	existing map[string]bool
	// shortExisted drops the last existence result from each response.
	shortExisted bool
	// putRequest is the last PutBlock request.
	putRequest *block_rpc.PutBlockRequest
	// batchRequests are the PutBlockBatch requests in order.
	batchRequests []*block_rpc.PutBlockBatchRequest
	// getRequest is the last GetBlock request.
	getRequest *block_rpc.GetBlockRequest
	// getResponse answers GetBlock when set.
	getResponse *block_rpc.GetBlockResponse
}

func (c *testBlockStoreClient) SRPCClient() srpc.Client {
	return nil
}

func (c *testBlockStoreClient) GetHashType(
	context.Context,
	*block_rpc.GetHashTypeRequest,
) (*block_rpc.GetHashTypeResponse, error) {
	return &block_rpc.GetHashTypeResponse{}, nil
}

func (c *testBlockStoreClient) GetSupportedFeatures(
	context.Context,
	*block_rpc.GetSupportedFeaturesRequest,
) (*block_rpc.GetSupportedFeaturesResponse, error) {
	c.featureCalls++
	return &block_rpc.GetSupportedFeaturesResponse{Features: c.features}, nil
}

func (c *testBlockStoreClient) PutBlock(
	_ context.Context,
	req *block_rpc.PutBlockRequest,
) (*block_rpc.PutBlockResponse, error) {
	c.putRequest = req
	return &block_rpc.PutBlockResponse{}, nil
}

func (c *testBlockStoreClient) PutBlockBatch(
	ctx context.Context,
	req *block_rpc.PutBlockBatchRequest,
) (*block_rpc.PutBlockBatchResponse, error) {
	// Record the batch and run the test's hook.
	c.batchEntries = req.GetEntries()
	c.batchRequests = append(c.batchRequests, req)
	if c.batchHook != nil {
		if err := c.batchHook(ctx, req); err != nil {
			return nil, err
		}
	}

	// Answer from the existing set, one result per entry.
	resp := &block_rpc.PutBlockBatchResponse{Existed: make([]bool, len(req.GetEntries()))}
	for i, entry := range req.GetEntries() {
		resp.Existed[i] = c.existing[string(entry.GetData())]
	}
	if c.shortExisted {
		resp.Existed = resp.Existed[:len(resp.Existed)-1]
	}
	return resp, nil
}

func (c *testBlockStoreClient) GetBlock(
	_ context.Context,
	req *block_rpc.GetBlockRequest,
) (*block_rpc.GetBlockResponse, error) {
	c.getRequest = req
	if c.getResponse != nil {
		return c.getResponse, nil
	}
	return &block_rpc.GetBlockResponse{}, nil
}

func (c *testBlockStoreClient) GetBlockExists(
	context.Context,
	*block_rpc.GetBlockExistsRequest,
) (*block_rpc.GetBlockExistsResponse, error) {
	return &block_rpc.GetBlockExistsResponse{}, nil
}

func (c *testBlockStoreClient) GetBlockExistsBatch(
	context.Context,
	*block_rpc.GetBlockExistsBatchRequest,
) (*block_rpc.GetBlockExistsBatchResponse, error) {
	return &block_rpc.GetBlockExistsBatchResponse{}, nil
}

func (c *testBlockStoreClient) RmBlock(
	context.Context,
	*block_rpc.RmBlockRequest,
) (*block_rpc.RmBlockResponse, error) {
	return &block_rpc.RmBlockResponse{}, nil
}

func (c *testBlockStoreClient) StatBlock(
	context.Context,
	*block_rpc.StatBlockRequest,
) (*block_rpc.StatBlockResponse, error) {
	return &block_rpc.StatBlockResponse{}, nil
}

func (c *testBlockStoreClient) Sync(
	context.Context,
	*block_rpc.SyncRequest,
) (*block_rpc.SyncResponse, error) {
	return &block_rpc.SyncResponse{}, nil
}

func TestBlockStoreGetSupportedFeaturesMasksReadOnlyWrites(t *testing.T) {
	// Configure a remote store that advertises batching and self-buffered features.
	remote := block.StoreFeatureNativeBatchPut |
		block.StoreFeatureNativeBatchExists |
		block.StoreFeatureSelfBuffered

	// Build the read-only block store over the test client.
	client := &testBlockStoreClient{features: remote}
	store := NewBlockStore(client, 0, true)

	// Compare every read against the expected masked feature set.
	expected := block.StoreFeatureNativeBatchExists | block.StoreFeatureSelfBuffered

	// Concurrent first readers must wait for the same initialized feature set.
	var readers sync.WaitGroup
	for range 16 {
		readers.Go(func() {
			if got := store.GetSupportedFeatures(); got != expected {
				t.Errorf("expected read-safe features on read-only client, got %v", got)
			}
		})
	}
	readers.Wait()

	// Read the cached feature set once more after all concurrent readers finish.
	got := store.GetSupportedFeatures()
	if got != expected {
		t.Fatalf("expected cached read-only feature set, got %v", got)
	}

	// Assert the remote was queried exactly once despite the concurrent readers.
	if client.featureCalls != 1 {
		t.Fatalf("expected one feature RPC call, got %d", client.featureCalls)
	}
}

func TestBlockStorePutBlockBatchForwardsRefs(t *testing.T) {
	// Build a write-through block store and batch entry with one forwarded ref.
	client := &testBlockStoreClient{}
	store := NewBlockStore(client, 0, false)
	ref := &block.BlockRef{}
	outRef := &block.BlockRef{}

	// Send one batch entry carrying the ref and payload through the store.
	if _, err := store.PutBlockBatch(context.Background(), []*block.PutBatchEntry{{
		Ref:  ref,
		Data: []byte("hello"),
		Refs: []*block.BlockRef{outRef},
	}}); err != nil {
		t.Fatal(err.Error())
	}

	// Assert the batch request carried exactly one entry.
	if len(client.batchEntries) != 1 {
		t.Fatalf("expected one batch entry, got %d", len(client.batchEntries))
	}

	// Assert the block refs were forwarded verbatim through the batch request.
	if got := client.batchEntries[0].GetRefs(); len(got) != 1 || got[0] != outRef {
		t.Fatalf("expected refs to forward through batch request")
	}
}

func TestBlockStorePutBlockBatchRejectsWrongExistenceLength(t *testing.T) {
	// Build a store whose remote answers with one result too few.
	client := &testBlockStoreClient{shortExisted: true}
	store := NewBlockStore(client, 0, false)

	// Send two entries and expect the mismatch instead of a short result.
	_, err := store.PutBlockBatch(context.Background(), []*block.PutBatchEntry{
		{Ref: &block.BlockRef{}, Data: []byte("one")},
		{Ref: &block.BlockRef{}, Data: []byte("two")},
	})
	if !errors.Is(err, ErrBatchExistenceMismatch) {
		t.Fatalf("err = %v, want %v", err, ErrBatchExistenceMismatch)
	}
}

// _ verifies the test client contract.
var _ block_rpc.SRPCBlockStoreClient = (*testBlockStoreClient)(nil)

func TestBlockStoreGetBlockSendsBackground(t *testing.T) {
	client := &testBlockStoreClient{}
	store := NewBlockStore(client, 0, false)
	for _, background := range []bool{true, false} {
		// Read through both block read paths with the class on the context.
		ctx := context.Background()
		if background {
			ctx = block.WithBackground(ctx)
		}
		if _, _, err := store.GetBlock(ctx, &block.BlockRef{}); err != nil {
			t.Fatal(err)
		}
		gotGet := client.getRequest.GetBackground()
		if _, err := store.GetStoredBlock(ctx, &block.BlockRef{}); err != nil {
			t.Fatal(err)
		}

		// Verify each request carries the class.
		if gotGet != background || client.getRequest.GetBackground() != background {
			t.Fatalf("background %v sent as GetBlock %v, GetStoredBlock %v", background, gotGet, client.getRequest.GetBackground())
		}
	}
}

func TestBlockStoreGetBlockRejectsWrongBytes(t *testing.T) {
	// Answer a read with bytes that do not hash to the requested ref.
	ref, err := block.BuildBlockRef([]byte("block"), nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &testBlockStoreClient{getResponse: &block_rpc.GetBlockResponse{Data: []byte("other"), Exists: true}}
	store := NewBlockStore(client, 0, false)

	// Both read paths refuse the bytes as corrupt.
	if _, _, err := store.GetBlock(t.Context(), ref); !errors.Is(err, block.ErrBlockCorrupt) {
		t.Fatalf("GetBlock of wrong bytes: %v, want ErrBlockCorrupt", err)
	}
	if _, err := store.GetStoredBlock(t.Context(), ref); !errors.Is(err, block.ErrBlockCorrupt) {
		t.Fatalf("GetStoredBlock of wrong bytes: %v, want ErrBlockCorrupt", err)
	}
}

// corruptStore reads every block as corrupt, as a store whose disk returned
// the wrong bytes does.
type corruptStore struct {
	block.NopStoreOps
}

func (corruptStore) GetBlock(_ context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	return nil, false, &block.CorruptError{Ref: ref, StoreID: "disk"}
}

func (s corruptStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return block.GetBlockWithoutRefs(ctx, s, ref)
}

// TestBlockStoreGetBlockKeepsCorruptClass checks that a corrupt read on the
// serving side reaches the client as ErrBlockCorrupt on both read paths, so
// the layers above a remote store take their corrupt branch.
func TestBlockStoreGetBlockKeepsCorruptClass(t *testing.T) {
	ref, err := block.BuildBlockRef([]byte("block"), nil)
	if err != nil {
		t.Fatal(err)
	}
	server := block_rpc_server.NewBlockStore(corruptStore{})
	for _, withRefs := range []bool{false, true} {
		resp, err := server.GetBlock(t.Context(), &block_rpc.GetBlockRequest{Ref: ref, WithRefs: withRefs})
		if err != nil {
			t.Fatal(err)
		}
		store := NewBlockStore(&testBlockStoreClient{getResponse: resp}, 0, false)
		if withRefs {
			_, err = store.GetStoredBlock(t.Context(), ref)
		} else {
			_, _, err = store.GetBlock(t.Context(), ref)
		}
		if !errors.Is(err, block.ErrBlockCorrupt) {
			t.Fatalf("read with refs %v: %v, want ErrBlockCorrupt", withRefs, err)
		}
	}
}

// serverBlockStoreClient answers the write RPCs from a real service.
type serverBlockStoreClient struct {
	testBlockStoreClient
	// server serves every write.
	server *block_rpc_server.BlockStore
}

func (c *serverBlockStoreClient) PutBlock(ctx context.Context, req *block_rpc.PutBlockRequest) (*block_rpc.PutBlockResponse, error) {
	return c.server.PutBlock(ctx, req)
}

func (c *serverBlockStoreClient) PutBlockBatch(ctx context.Context, req *block_rpc.PutBlockBatchRequest) (*block_rpc.PutBlockBatchResponse, error) {
	return c.server.PutBlockBatch(ctx, req)
}

func (c *serverBlockStoreClient) RmBlock(ctx context.Context, req *block_rpc.RmBlockRequest) (*block_rpc.RmBlockResponse, error) {
	return c.server.RmBlock(ctx, req)
}

func (c *serverBlockStoreClient) GetBlock(ctx context.Context, req *block_rpc.GetBlockRequest) (*block_rpc.GetBlockResponse, error) {
	return c.server.GetBlock(ctx, req)
}

func (c *serverBlockStoreClient) GetBlockExists(ctx context.Context, req *block_rpc.GetBlockExistsRequest) (*block_rpc.GetBlockExistsResponse, error) {
	return c.server.GetBlockExists(ctx, req)
}

func (c *serverBlockStoreClient) GetBlockExistsBatch(ctx context.Context, req *block_rpc.GetBlockExistsBatchRequest) (*block_rpc.GetBlockExistsBatchResponse, error) {
	return c.server.GetBlockExistsBatch(ctx, req)
}

// unavailableStore fails every read as a store whose backend is out of reach.
type unavailableStore struct {
	block.NopStoreOps
}

func (unavailableStore) GetBlock(context.Context, *block.BlockRef) ([]byte, bool, error) {
	return nil, false, block.ErrUnavailable
}

func (s unavailableStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return block.GetBlockWithoutRefs(ctx, s, ref)
}

func (unavailableStore) GetBlockExists(context.Context, *block.BlockRef) (bool, error) {
	return false, block.ErrUnavailable
}

func (unavailableStore) GetBlockExistsBatch(context.Context, []*block.BlockRef) ([]bool, error) {
	return nil, block.ErrUnavailable
}

// TestBlockStoreReadsKeepIdentity checks that a serving store's registered
// read failure reaches the client with its identity on every read path, so a
// caller can tell an unreachable store from a missing or corrupt block.
func TestBlockStoreReadsKeepIdentity(t *testing.T) {
	ref, err := block.BuildBlockRef([]byte("block"), nil)
	if err != nil {
		t.Fatal(err)
	}
	server := block_rpc_server.NewBlockStore(unavailableStore{})
	store := NewBlockStore(&serverBlockStoreClient{server: server}, 0, false)

	_, _, getErr := store.GetBlock(t.Context(), ref)
	_, storedErr := store.GetStoredBlock(t.Context(), ref)
	_, existsErr := store.GetBlockExists(t.Context(), ref)
	_, batchErr := store.GetBlockExistsBatch(t.Context(), []*block.BlockRef{ref})
	for name, err := range map[string]error{"GetBlock": getErr, "GetStoredBlock": storedErr, "GetBlockExists": existsErr, "GetBlockExistsBatch": batchErr} {
		if !errors.Is(err, block.ErrUnavailable) || errors.Is(err, block.ErrBlockCorrupt) {
			t.Fatalf("%s: %v, want block.ErrUnavailable", name, err)
		}
	}
}

// TestBlockStoreWritesKeepNotWrite checks that a serving store's read-only
// refusal reaches the client as tx.ErrNotWrite on every write path, so a
// caller can tell a read transaction's refusal from a failed write.
func TestBlockStoreWritesKeepNotWrite(t *testing.T) {
	data := []byte("block")
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := block_rpc_server.NewBlockStore(block.NewReadOnlyStore(block.NopStoreOps{}))
	store := NewBlockStore(&serverBlockStoreClient{server: server}, 0, false)

	_, _, putErr := store.PutBlock(t.Context(), data, nil)
	_, batchErr := store.PutBlockBatch(t.Context(), []*block.PutBatchEntry{{Ref: ref, Data: data}})
	rmErr := store.RmBlock(t.Context(), ref)
	for name, err := range map[string]error{"PutBlock": putErr, "PutBlockBatch": batchErr, "RmBlock": rmErr} {
		if !errors.Is(err, tx.ErrNotWrite) || err.Error() != tx.ErrNotWrite.Error() {
			t.Fatalf("%s: %v, want tx.ErrNotWrite", name, err)
		}
	}
}

// TestBlockStoreWritesSendBackground verifies every write request carries the
// caller's background class, including each request of a split batch.
func TestBlockStoreWritesSendBackground(t *testing.T) {
	for _, background := range []bool{true, false} {
		client := &testBlockStoreClient{}
		store := NewBlockStore(client, 0, false)
		ctx := context.Background()
		if background {
			ctx = block.WithBackground(ctx)
		}

		// A batch over the request limit splits, and each request carries the class.
		data := make([]byte, 3<<20)
		entries := []*block.PutBatchEntry{{Data: data}, {Data: data}}
		if _, err := store.PutBlockBatch(ctx, entries); err != nil {
			t.Fatal(err)
		}
		if len(client.batchRequests) != 2 {
			t.Fatalf("batch sent as %d requests, want 2", len(client.batchRequests))
		}
		for i, req := range client.batchRequests {
			if req.GetBackground() != background {
				t.Fatalf("background %v sent as batch request %d %v", background, i, req.GetBackground())
			}
		}

		// One put keeps the caller's options and adds the class.
		opts := &block.PutOpts{Sync: true}
		_, _, _ = store.PutBlock(ctx, []byte("block"), opts)
		if got := client.putRequest.GetPutOpts().GetBackground(); got != background {
			t.Fatalf("background %v sent as PutBlock %v", background, got)
		}
		if !client.putRequest.GetPutOpts().GetSync() || opts.GetBackground() {
			t.Fatal("PutBlock lost the caller's options or changed them in place")
		}
	}
}

// TestBlockStoreStoredViewSkipsKeptBlocks checks that the stored view of the
// client reports a block the remote only keeps in memory as absent, while
// reads still find it, both when the served store keeps blocks itself and
// when the service names the store beneath one that hides it, as a cursor's
// transaction store does.
func TestBlockStoreStoredViewSkipsKeptBlocks(t *testing.T) {
	ctx := t.Context()
	for _, keeping := range []bool{false, true} {
		inner := block_mock.NewMockStore(0)
		pending := block.NewPendingStore(inner, 1<<20)
		server := block_rpc_server.NewBlockStore(pending)
		if keeping {
			hidden := struct{ block.StoreOps }{pending}
			server = block_rpc_server.NewKeepingBlockStore(hidden, inner)
		}
		store := NewBlockStore(&serverBlockStoreClient{server: server}, 0, false)

		// Keep a block in memory only.
		ref, _, err := pending.PutBlock(ctx, []byte("kept, not stored"), &block.PutOpts{RefsKnown: true})
		if err != nil {
			t.Fatal(err)
		}
		if found, err := store.GetBlockExists(ctx, ref); err != nil || !found {
			t.Fatalf("keeping %v: read view found kept block = %v, %v; want true", keeping, found, err)
		}
		stored := block.StoredStore(store)
		if found, err := stored.GetBlockExists(ctx, ref); err != nil || found {
			t.Errorf("keeping %v: stored view found kept block = %v, %v; want false", keeping, found, err)
		}
		if found, err := stored.GetBlockExistsBatch(ctx, []*block.BlockRef{ref}); err != nil || found[0] {
			t.Errorf("keeping %v: stored batch found kept block = %v, %v; want false", keeping, found, err)
		}

		// Once stored, the stored view reports it.
		if _, _, err := inner.PutBlock(ctx, []byte("kept, not stored"), nil); err != nil {
			t.Fatal(err)
		}
		if found, err := stored.GetBlockExists(ctx, ref); err != nil || !found {
			t.Errorf("keeping %v: stored view missed stored block = %v, %v; want true", keeping, found, err)
		}
	}
}
