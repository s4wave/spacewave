package object_rpc_server

import (
	"context"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/keyed"
	rpc_kvtx "github.com/s4wave/spacewave/db/kvtx/rpc"
	object_rpc "github.com/s4wave/spacewave/db/object/rpc"
	object_store "github.com/s4wave/spacewave/db/object/store"
)

// ObjectStore implements the server with a ObjectStore.
type ObjectStore struct {
	// store is the underlying ObjectStore.
	store object_store.Store
	// kvtxStores is the set of open object stores.
	kvtxStores *keyed.KeyedRefCount[string, *kvtxStoreTracker]
}

// NewObjectStore constructs a new ObjectStore.
func NewObjectStore(ctx context.Context, store object_store.Store) *ObjectStore {
	st := &ObjectStore{
		store: store,
	}
	st.kvtxStores = keyed.NewKeyedRefCount(
		st.newKvtxStoreTracker,
		keyed.WithExitCb(st.kvtxStoreTrackerExited),
	)
	st.kvtxStores.SetContext(ctx, true)
	return st
}

// ObjectStoreRpc opens a RpcStream for a ObjectStore.
func (s *ObjectStore) ObjectStoreRpc(
	strm object_rpc.SRPCObjectStore_ObjectStoreRpcStream,
) error {
	return rpcstream.HandleRpcStream(strm, s.GetObjectStoreMux)
}

// DeleteObjectStore removes an object store by id.
func (s *ObjectStore) DeleteObjectStore(
	ctx context.Context,
	req *object_rpc.DeleteObjectStoreRequest,
) (*object_rpc.DeleteObjectStoreResponse, error) {
	// Delete the requested object store and record any error identities.
	resp := &object_rpc.DeleteObjectStoreResponse{}
	if err := s.store.DeleteObjectStore(ctx, req.GetObjectStoreId()); err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	}
	return resp, nil
}

// GetObjectStoreMux returns the srpc.Mux for an object store.
func (s *ObjectStore) GetObjectStoreMux(ctx context.Context, objStoreID string, _ func()) (srpc.Invoker, func(), error) {
	// Acquire the keyed object-store tracker.
	ref, tracker, _ := s.kvtxStores.AddKeyRef(objStoreID)
	st, err := tracker.waitStore(ctx)
	if err != nil {
		ref.Release()
		return nil, nil, err
	}

	// Register the object-store RPC implementation.
	mux := srpc.NewMux()
	if err := rpc_kvtx.SRPCRegisterKvtx(mux, st); err != nil {
		ref.Release()
		return nil, nil, err
	}
	return mux, ref.Release, nil
}

// _ is a type assertion
var _ object_rpc.SRPCObjectStoreServer = (*ObjectStore)(nil)
