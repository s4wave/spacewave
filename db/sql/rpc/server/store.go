package sql_rpc_server

import (
	"context"
	"errors"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	hydra_sql "github.com/s4wave/spacewave/db/sql"
	sql_rpc "github.com/s4wave/spacewave/db/sql/rpc"
	tx_rpc_server "github.com/s4wave/spacewave/db/tx/rpc/server"
)

// Store wraps a SQL store in a RPC service.
type Store struct {
	// store is the underlying SQL store.
	store hydra_sql.SqlStore
	// txs routes operation streams to the open transactions.
	txs tx_rpc_server.Routes
}

// NewStore constructs a new Store.
func NewStore(store hydra_sql.SqlStore) *Store {
	return &Store{store: store}
}

// newOpsMux builds the mux that serves the operations of sqlTx.
func newOpsMux(ctx context.Context, sqlTx hydra_sql.SqlTransaction) (srpc.Mux, error) {
	// Obtain SQL operations and register their transaction RPC mux.
	ops, err := sqlTx.GetSqlOps(ctx)
	if err != nil {
		return nil, err
	}
	mux := srpc.NewMux()
	if err := sql_rpc.SRPCRegisterSqlOps(mux, NewOps(ops)); err != nil {
		return nil, err
	}
	return mux, nil
}

// SqlTransaction starts and manages a SQL transaction.
func (s *Store) SqlTransaction(strm sql_rpc.SRPCSql_SqlTransactionStream) error {
	// Require the SQL transaction initialization request.
	req, err := strm.Recv()
	if err != nil {
		return err
	}
	init := req.GetInit()
	if init == nil {
		return errors.New("expected init request")
	}

	// Open the SQL transaction and arrange its stream cleanup.
	sqlTx, err := s.store.NewSqlTransaction(strm.Context(), init.GetWrite(), init.GetDsn())
	var errStr, txID string
	if err != nil {
		errStr = err.Error()
	} else {
		// Route operation streams to the new transaction, or discard it.
		mux, muxErr := newOpsMux(strm.Context(), sqlTx)
		if muxErr != nil {
			sqlTx.Discard()
			return muxErr
		}
		txID = s.txs.Add(mux)
	}
	defer func() {
		// Remove the transaction route before closing operations and
		// discarding the transaction.
		s.txs.Close(txID)
		if sqlTx != nil {
			sqlTx.Discard()
		}
	}()

	// Acknowledge the transaction routing ID or creation error.
	txErr := strm.Send(&sql_rpc.SqlTransactionResponse{
		Body: &sql_rpc.SqlTransactionResponse_Ack{
			Ack: &sql_rpc.SqlTransactionAck{
				Error:         errStr,
				TransactionId: txID,
			},
		},
	})
	if err != nil || txErr != nil {
		return txErr
	}

	// Require a commit or discard request for the transaction.
	req, err = strm.Recv()
	if err != nil {
		return err
	}
	doCommit, doDiscard := req.GetCommit(), req.GetDiscard()
	if !doCommit && !doDiscard {
		return errors.New("expected commit or discard but got neither")
	}

	// Remove the transaction route and close its active operations streams.
	var completeErrStr string
	var commitErr error
	s.txs.Close(txID)

	// Commit or discard the SQL transaction and retain the completion error.
	if doCommit {
		commitErr = sqlTx.Commit(strm.Context())
		if commitErr != nil {
			completeErrStr = commitErr.Error()
		}
	} else {
		sqlTx.Discard()
	}

	return strm.Send(&sql_rpc.SqlTransactionResponse{
		Body: &sql_rpc.SqlTransactionResponse_Complete{
			Complete: &sql_rpc.SqlTransactionComplete{
				Error:     completeErrStr,
				Committed: doCommit && commitErr == nil,
				Discarded: doDiscard || commitErr != nil,
			},
		},
	})
}

// SqlTransactionRpc proxies a RPC to the SqlOps service for the transaction.
func (s *Store) SqlTransactionRpc(strm sql_rpc.SRPCSql_SqlTransactionRpcStream) error {
	return rpcstream.HandleRpcStream(strm, s.GetSqlOpsMux)
}

// GetSqlOpsMux returns the SqlOpsServer mux for the given transaction id.
func (s *Store) GetSqlOpsMux(ctx context.Context, txID string, released func()) (srpc.Invoker, func(), error) {
	return s.txs.Acquire(txID, released)
}

// _ is a type assertion.
var _ sql_rpc.SRPCSqlServer = (*Store)(nil)
