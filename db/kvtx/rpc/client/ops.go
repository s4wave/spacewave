package kvtx_rpc_client

import (
	"context"
	"errors"
	"io"
	"sync/atomic"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_rpc "github.com/s4wave/spacewave/db/kvtx/rpc"
)

// Ops implements TxOps with a KvtxOps service.
type Ops struct {
	// client is the service client.
	client kvtx_rpc.SRPCKvtxOpsClient
	// released indicates if the operations have been released.
	released *atomic.Bool
}

// NewOps constructs a new TxOps.
func NewOps(client kvtx_rpc.SRPCKvtxOpsClient, released *atomic.Bool) *Ops {
	if released == nil {
		released = &atomic.Bool{}
	}
	return &Ops{
		client:   client,
		released: released,
	}
}

// Size checks the number of key/value pairs in the store.
func (o *Ops) Size(ctx context.Context) (uint64, error) {
	if o.released.Load() {
		return 0, kvtx.ErrDiscarded
	}
	resp, err := o.client.KeyCount(ctx, &kvtx_rpc.KeyCountRequest{})
	return resp.GetKeyCount(), o.err(err, resp.GetError(), resp.GetErrorCodes())
}

// Get looks up a key and data from the store.
func (o *Ops) Get(ctx context.Context, key []byte) (data []byte, found bool, err error) {
	// Require live transaction operations before reading a remote key.
	if o.released.Load() {
		return nil, false, kvtx.ErrDiscarded
	}

	// Read the remote key and preserve its error identities.
	resp, err := o.client.KeyData(ctx, kvtx_rpc.NewKeyRequest(key))
	if err := o.err(err, resp.GetError(), resp.GetErrorCodes()); err != nil {
		return nil, false, err
	}
	return resp.GetData(), resp.GetFound(), nil
}

// Ops does not implement kvtx.BatchTxOps because KvtxOps has no batch read RPC.
// kvtx.GetBatch therefore uses individual Get calls for remote stores.

// Set sets a key in the store.
func (o *Ops) Set(ctx context.Context, key []byte, value []byte) error {
	if o.released.Load() {
		return kvtx.ErrDiscarded
	}
	resp, err := o.client.SetKey(ctx, &kvtx_rpc.KvtxSetKeyRequest{
		Key:   key,
		Value: value,
	})
	if err := o.err(err, resp.GetError(), resp.GetErrorCodes()); err != nil {
		return err
	}
	return nil
}

// Delete removes a key from the store.
func (o *Ops) Delete(ctx context.Context, key []byte) error {
	if o.released.Load() {
		return kvtx.ErrDiscarded
	}
	resp, err := o.client.DeleteKey(ctx, &kvtx_rpc.KvtxDeleteKeyRequest{
		Key: key,
	})
	if err := o.err(err, resp.GetError(), resp.GetErrorCodes()); err != nil {
		return err
	}
	return nil
}

// Exists checks if a key exists in the store.
func (o *Ops) Exists(ctx context.Context, key []byte) (bool, error) {
	if o.released.Load() {
		return false, kvtx.ErrDiscarded
	}
	resp, err := o.client.KeyExists(ctx, kvtx_rpc.NewKeyRequest(key))
	if err := o.err(err, resp.GetError(), resp.GetErrorCodes()); err != nil {
		return false, err
	}
	return resp.GetFound(), err
}

// Iterate iterates over the store.
func (o *Ops) Iterate(ctx context.Context, prefix []byte, sort bool, reverse bool) kvtx.Iterator {
	// Open an iterator stream for live transaction operations.
	if o.released.Load() {
		return kvtx.NewErrIterator(kvtx.ErrDiscarded)
	}
	itClient, err := o.client.Iterate(ctx)
	if err != nil {
		return kvtx.NewErrIterator(err)
	}

	// Initialize the remote iterator with its traversal options.
	err = itClient.Send(&kvtx_rpc.KvtxIterateRequest{
		Body: &kvtx_rpc.KvtxIterateRequest_Init{
			Init: &kvtx_rpc.KvtxIterateInit{
				Prefix:  prefix,
				Sort:    sort,
				Reverse: reverse,
			},
		},
	})
	if err != nil {
		_ = itClient.Close()
		return kvtx.NewErrIterator(err)
	}

	// wait for init packet
	ackMsg, err := itClient.Recv()
	if err != nil {
		_ = itClient.Close()
		return kvtx.NewErrIterator(err)
	}
	switch m := ackMsg.GetBody().(type) {
	case *kvtx_rpc.KvtxIterateResponse_ReqError:
		_ = itClient.Close()
		return kvtx.NewErrIterator(srpc.NewRemoteError(m.ReqError, ackMsg.GetErrorCodes()...))
	case *kvtx_rpc.KvtxIterateResponse_Ack:
		break
	default:
		_ = itClient.Close()
		return kvtx.NewErrIterator(errors.New("unexpected response to iterator init"))
	}

	// return iterator object
	return newIterator(itClient)
}

// ScanPrefix scans for key/value pairs with a key prefix.
func (o *Ops) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error {
	if o.released.Load() {
		return kvtx.ErrDiscarded
	}
	if cb == nil {
		// nothing to do
		return nil
	}
	return o.scanPrefix(ctx, prefix, false, cb)
}

// ScanPrefixKeys scans for keys with a key prefix.
func (o *Ops) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	if o.released.Load() {
		return kvtx.ErrDiscarded
	}
	if cb == nil {
		// nothing to do
		return nil
	}
	return o.scanPrefix(ctx, prefix, true, func(key, _ []byte) error {
		return cb(key)
	})
}

// scanPrefix performs the ScanPrefix and ScanPrefixKeys requests.
func (o *Ops) scanPrefix(ctx context.Context, prefix []byte, onlyKeys bool, cb func(key, value []byte) error) error {
	client, err := o.client.ScanPrefix(ctx, &kvtx_rpc.KvtxScanPrefixRequest{
		Prefix:   prefix,
		OnlyKeys: onlyKeys,
	})
	if err != nil {
		return err
	}
	defer client.Close()

	for {
		resp, err := client.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}

		if errStr := resp.GetError(); errStr != "" {
			return srpc.NewRemoteError(errStr, resp.GetErrorCodes()...)
		}

		if key := resp.GetKey(); len(key) != 0 {
			if err := cb(key, resp.GetValue()); err != nil {
				return err
			}
		}
	}
}

// err converts an RPC or in-band operation error into a client error.
func (o *Ops) err(err error, errStr string, errorCodes []srpc.ErrorCode) error {
	// Map closed-stream RPC failures to a discarded transaction.
	if err != nil {
		if errors.Is(err, srpc.ErrCompleted) || errors.Is(err, io.EOF) {
			return kvtx.ErrDiscarded
		}
		return err
	}

	// Rebuild any in-band error with its remote sentinel identities.
	if errStr != "" {
		return srpc.NewRemoteError(errStr, errorCodes...)
	}
	return nil
}

// _ is a type assertion
var _ kvtx.TxOps = (*Ops)(nil)
