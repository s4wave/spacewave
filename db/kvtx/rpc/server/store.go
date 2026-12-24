package kvtx_rpc_server

import (
	"context"
	"errors"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_rpc "github.com/s4wave/spacewave/db/kvtx/rpc"
	tx_rpc_server "github.com/s4wave/spacewave/db/tx/rpc/server"
)

// Store wraps a kvtx store in a RPC service.
type Store struct {
	// store is the underlying kvtx store.
	store kvtx.Store
	// txs routes operation streams to the open transactions.
	txs tx_rpc_server.Routes
}

// NewStore constructs a new Store.
func NewStore(store kvtx.Store) *Store {
	return &Store{store: store}
}

// newOpsMux builds the mux that serves the operations of tx.
func newOpsMux(tx kvtx.Tx) (srpc.Mux, error) {
	mux := srpc.NewMux()
	if err := kvtx_rpc.SRPCRegisterKvtxOps(mux, NewOps(tx)); err != nil {
		return nil, err
	}
	return mux, nil
}

// KvtxTransaction starts & manages a key-value transaction.
func (s *Store) KvtxTransaction(strm kvtx_rpc.SRPCKvtx_KvtxTransactionStream) error {
	// Receive the KV transaction initialization request from the RPC stream.
	req, err := strm.Recv()
	if err != nil {
		return err
	}

	// Open the KV transaction and register its operations route when successful.
	write := req.GetInit().GetWrite()
	tx, err := s.store.NewTransaction(strm.Context(), write)
	var errStr, txID string
	var errCodes []srpc.ErrorCode
	if err != nil {
		errStr = err.Error()
		errCodes = srpc.ErrorCodesOf(err)
	} else {
		// Route operation streams to the new transaction, or discard it.
		mux, muxErr := newOpsMux(tx)
		if muxErr != nil {
			tx.Discard()
			return muxErr
		}
		txID = s.txs.Add(mux)
	}

	// ensure tx is discarded and removed on return
	defer func() {
		s.txs.Close(txID)
		if tx != nil {
			tx.Discard()
		}
	}()

	// Acknowledge the KV transaction identifier or its storage failure.
	txErr := strm.Send(&kvtx_rpc.KvtxTransactionResponse{
		Body: &kvtx_rpc.KvtxTransactionResponse_Ack{
			Ack: &kvtx_rpc.KvtxTransactionAck{
				Error:         errStr,
				TransactionId: txID,
				ErrorCodes:    errCodes,
			},
		},
	})
	if err != nil || txErr != nil {
		return txErr
	}

	// wait for commit or discard
	req, err = strm.Recv()
	if err != nil {
		return err
	}
	doCommit, doDiscard := req.GetCommit(), req.GetDiscard()
	if !doCommit && !doDiscard {
		return errors.New("expected commit or discard but got neither")
	}

	// Close the KV operations route before committing or discarding the transaction.
	var commitErrStr string
	var commitErr error
	var commitErrCodes []srpc.ErrorCode
	s.txs.Close(txID)

	// Commit or discard the KV transaction and retain its completion error.
	if doCommit {
		commitErr = tx.Commit(strm.Context())
		if commitErr != nil {
			commitErrStr = commitErr.Error()
			commitErrCodes = srpc.ErrorCodesOf(commitErr)
		}
	} else {
		tx.Discard()
	}

	return strm.Send(&kvtx_rpc.KvtxTransactionResponse{
		Body: &kvtx_rpc.KvtxTransactionResponse_Complete{
			Complete: &kvtx_rpc.KvtxTransactionComplete{
				Error:      commitErrStr,
				Committed:  doCommit && commitErr == nil,
				Discarded:  doDiscard || commitErr != nil,
				ErrorCodes: commitErrCodes,
			},
		},
	})
}

// KvtxTransactionRpc proxies a RPC to the KvtxOps service for the transaction.
func (s *Store) KvtxTransactionRpc(strm kvtx_rpc.SRPCKvtx_KvtxTransactionRpcStream) error {
	return rpcstream.HandleRpcStream(strm, s.GetKvtxOpsMux)
}

// Watch streams key/value snapshots after committed store changes.
func (s *Store) Watch(req *kvtx_rpc.KvtxWatchRequest, strm kvtx_rpc.SRPCKvtx_WatchStream) error {
	// Stream a bounded KV watch when the request specifies snapshot limits.
	limits := kvtx.WatchLimits{MaxRecords: req.GetMaxRecords(), MaxBytes: req.GetMaxBytes()}
	if limits.MaxRecords != 0 || limits.MaxBytes != 0 {
		bounded, ok := s.store.(kvtx.BoundedWatchStore)
		if !ok {
			return strm.Send(&kvtx_rpc.KvtxWatchResponse{
				Error:      kvtx.ErrWatchUnsupported.Error(),
				ErrorCodes: srpc.ErrorCodesOf(kvtx.ErrWatchUnsupported),
			})
		}
		err := bounded.WatchPrefixBounded(strm.Context(), req.GetPrefix(), limits, func(entries []kvtx.WatchEntry) error {
			return sendWatchResponse(strm, req, entries)
		})
		if errors.Is(err, kvtx.ErrWatchLimit) {
			return strm.Send(&kvtx_rpc.KvtxWatchResponse{
				Error:         err.Error(),
				LimitExceeded: true,
				ErrorCodes:    srpc.ErrorCodesOf(err),
			})
		}
		return err
	}

	// Retain the unbounded watch path for public compatibility.
	watchStore, ok := s.store.(kvtx.WatchStore)
	if !ok {
		return strm.Send(&kvtx_rpc.KvtxWatchResponse{
			Error:      kvtx.ErrWatchUnsupported.Error(),
			ErrorCodes: srpc.ErrorCodesOf(kvtx.ErrWatchUnsupported),
		})
	}
	return watchStore.WatchPrefix(strm.Context(), req.GetPrefix(), func(entries []kvtx.WatchEntry) error {
		return sendWatchResponse(strm, req, entries)
	})
}

// sendWatchResponse encodes one watched snapshot for the stream.
func sendWatchResponse(strm kvtx_rpc.SRPCKvtx_WatchStream, req *kvtx_rpc.KvtxWatchRequest, entries []kvtx.WatchEntry) error {
	resp := &kvtx_rpc.KvtxWatchResponse{
		Entries: make([]*kvtx_rpc.KvtxWatchEntry, 0, len(entries)),
	}
	for _, entry := range entries {
		watchEntry := &kvtx_rpc.KvtxWatchEntry{Key: entry.Key}
		if !req.GetOnlyKeys() {
			watchEntry.Value = entry.Value
		}
		resp.Entries = append(resp.Entries, watchEntry)
	}
	return strm.Send(resp)
}

// GetKvtxOpsMux returns the KvtxOpsServer mux for the given transaction id.
func (s *Store) GetKvtxOpsMux(ctx context.Context, txID string, released func()) (srpc.Invoker, func(), error) {
	return s.txs.Acquire(txID, released)
}

// _ is a type assertion
var _ kvtx_rpc.SRPCKvtxServer = (*Store)(nil)
