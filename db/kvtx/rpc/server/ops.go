package kvtx_rpc_server

import (
	"context"
	"errors"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_rpc "github.com/s4wave/spacewave/db/kvtx/rpc"
)

// Ops implements the kvtx transaction operations.
type Ops struct {
	// ops is the underlying ops interface.
	ops kvtx.TxOps
}

// NewOps constructs a new KvtxOps service.
func NewOps(ops kvtx.TxOps) *Ops {
	return &Ops{ops: ops}
}

// KeyCount counts the keys in the store.
func (o *Ops) KeyCount(ctx context.Context, _ *kvtx_rpc.KeyCountRequest) (*kvtx_rpc.KeyCountResponse, error) {
	count, err := o.ops.Size(ctx)
	if err != nil {
		return &kvtx_rpc.KeyCountResponse{
			Error:      err.Error(),
			ErrorCodes: srpc.ErrorCodesOf(err),
		}, nil
	}
	return &kvtx_rpc.KeyCountResponse{KeyCount: count}, nil
}

// KeyData looks up data for a key.
func (o *Ops) KeyData(ctx context.Context, req *kvtx_rpc.KvtxKeyRequest) (*kvtx_rpc.KvtxKeyDataResponse, error) {
	// Read the requested KV record and encode its value or error identities.
	key := req.GetKey()
	data, found, err := o.ops.Get(ctx, key)
	resp := &kvtx_rpc.KvtxKeyDataResponse{}
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	} else {
		resp.Data = data
		resp.Found = found
	}
	return resp, nil
}

// KeyExists checks if the key exists in the store.
func (o *Ops) KeyExists(ctx context.Context, req *kvtx_rpc.KvtxKeyRequest) (*kvtx_rpc.KvtxKeyExistsResponse, error) {
	// Check the requested KV key and encode its presence or error identities.
	key := req.GetKey()
	found, err := o.ops.Exists(ctx, key)
	resp := &kvtx_rpc.KvtxKeyExistsResponse{}
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	} else {
		resp.Found = found
	}
	return resp, nil
}

// SetKey sets the key in the store.
func (o *Ops) SetKey(ctx context.Context, req *kvtx_rpc.KvtxSetKeyRequest) (*kvtx_rpc.KvtxSetKeyResponse, error) {
	err := o.ops.Set(ctx, req.GetKey(), req.GetValue())
	resp := &kvtx_rpc.KvtxSetKeyResponse{}
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	}
	return resp, nil
}

// DeleteKey removes a key from the transaction.
func (o *Ops) DeleteKey(ctx context.Context, req *kvtx_rpc.KvtxDeleteKeyRequest) (*kvtx_rpc.KvtxDeleteKeyResponse, error) {
	err := o.ops.Delete(ctx, req.GetKey())
	resp := &kvtx_rpc.KvtxDeleteKeyResponse{}
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	}
	return resp, nil
}

// ScanPrefix scans for key/value pairs with a key prefix.
func (o *Ops) ScanPrefix(req *kvtx_rpc.KvtxScanPrefixRequest, strm kvtx_rpc.SRPCKvtxOps_ScanPrefixStream) error {
	var err error
	if req.GetOnlyKeys() {
		err = o.ops.ScanPrefixKeys(strm.Context(), req.GetPrefix(), func(key []byte) error {
			return strm.Send(&kvtx_rpc.KvtxScanPrefixResponse{
				Key: key,
			})
		})
	} else {
		err = o.ops.ScanPrefix(strm.Context(), req.GetPrefix(), func(key, value []byte) error {
			return strm.Send(&kvtx_rpc.KvtxScanPrefixResponse{
				Key:   key,
				Value: value,
			})
		})
	}
	if err != nil {
		return strm.Send(&kvtx_rpc.KvtxScanPrefixResponse{
			Error:      err.Error(),
			ErrorCodes: srpc.ErrorCodesOf(err),
		})
	}
	return nil
}

// Iterate iterates over the kvtx store.
func (o *Ops) Iterate(strm kvtx_rpc.SRPCKvtxOps_IterateStream) error {
	// Receive the KV iterator initialization request from the RPC stream.
	initReq, err := strm.Recv()
	if err != nil {
		return err
	}

	// Open the KV iterator and arrange its release with the RPC stream.
	init := initReq.GetInit()
	it := o.ops.Iterate(strm.Context(), init.GetPrefix(), init.GetSort(), init.GetReverse())
	if it == nil {
		err = errors.New("iterate returned nil iterator")
	} else {
		err = it.Err()
		defer it.Close()
	}

	// Prepare KV iterator request error responses with their error identities.
	sendReqErr := func(err error) error {
		return strm.Send(&kvtx_rpc.KvtxIterateResponse{
			ErrorCodes: srpc.ErrorCodesOf(err),
			Body: &kvtx_rpc.KvtxIterateResponse_ReqError{
				ReqError: err.Error(),
			},
		})
	}

	// Acknowledge KV iterator initialization or report its failure.
	if err != nil {
		return sendReqErr(err)
	} else {
		if err := strm.Send(&kvtx_rpc.KvtxIterateResponse{
			Body: &kvtx_rpc.KvtxIterateResponse_Ack{
				Ack: true,
			},
		}); err != nil {
			return err
		}
	}

	// Prepare KV iterator status responses with the current key and error identities.
	sendStatus := func(valid bool) error {
		// Read the KV iterator key and error for its status response.
		key := it.Key()
		var itErrStr string
		var itErrCodes []srpc.ErrorCode
		itErr := it.Err()
		if itErr != nil {
			itErrStr = itErr.Error()
			itErrCodes = srpc.ErrorCodesOf(itErr)
		}
		return strm.Send(&kvtx_rpc.KvtxIterateResponse{
			Body: &kvtx_rpc.KvtxIterateResponse_Status{
				Status: &kvtx_rpc.KvtxIterateStatus{
					Error:      itErrStr,
					ErrorCodes: itErrCodes,
					Valid:      valid,
					Key:        key,
				},
			},
		})
	}

	// Handle KV iterator requests until the RPC stream closes.
	for {
		// Receive the next KV iterator operation from the RPC stream.
		msg, err := strm.Recv()
		if err != nil {
			return err
		}

		// Execute the requested KV iterator operation and send its response.
		switch m := msg.GetBody().(type) {
		case *kvtx_rpc.KvtxIterateRequest_Init:
			return errors.New("init sent multiple times")
		case *kvtx_rpc.KvtxIterateRequest_LookupValue:
			if !m.LookupValue {
				break
			}
			val, err := it.Value()
			if err != nil {
				if sendErr := sendReqErr(err); sendErr != nil {
					return sendErr
				}
				break
			}
			if err := strm.Send(&kvtx_rpc.KvtxIterateResponse{
				Body: &kvtx_rpc.KvtxIterateResponse_Value{
					Value: val,
				},
			}); err != nil {
				return err
			}
		case *kvtx_rpc.KvtxIterateRequest_Next:
			if !m.Next {
				continue
			}
			valid := it.Next()
			if err := sendStatus(valid); err != nil {
				return err
			}
		case *kvtx_rpc.KvtxIterateRequest_Seek:
			if len(m.Seek) == 0 {
				continue
			}
			if err := it.Seek(m.Seek); err != nil {
				if sendErr := sendReqErr(err); sendErr != nil {
					return sendErr
				}
			} else if err := sendStatus(it.Valid()); err != nil {
				return err
			}
		case *kvtx_rpc.KvtxIterateRequest_SeekBeginning:
			if !m.SeekBeginning {
				continue
			}
			if err := it.Seek(nil); err != nil {
				if sendErr := sendReqErr(err); sendErr != nil {
					return sendErr
				}
			} else if err := sendStatus(it.Valid()); err != nil {
				return err
			}
		case *kvtx_rpc.KvtxIterateRequest_Close:
			if !m.Close {
				continue
			}
			it.Close()
			if err := strm.Send(&kvtx_rpc.KvtxIterateResponse{
				Body: &kvtx_rpc.KvtxIterateResponse_Closed{
					Closed: true,
				},
			}); err != nil {
				return err
			}
			return nil
		}
	}
}

// _ is a type assertion
var _ kvtx_rpc.SRPCKvtxOpsServer = (*Ops)(nil)
