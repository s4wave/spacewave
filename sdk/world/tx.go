package s4wave_world

import (
	"context"

	"github.com/pkg/errors"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	"github.com/s4wave/spacewave/db/world"
)

// Tx represents a transaction against the world state.
// Tx implements the world state transaction interfaces. It provides the full
// WorldState read and write interface it inherits, and the Commit and Discard
// operations of tx.Tx.
//
// Tx maintains state across multiple RPC calls, enabling complex multi-step
// operations within a single transaction. Always call Discard() when done.
//
// Concurrent calls to WorldState functions should be supported.
type Tx struct {
	*WorldState
	txService SRPCTxResourceServiceClient
	// reruns is set for a write opened as one that reruns, which may wait for
	// the writer in Commit.
	reruns bool
}

// NewTx creates a new Tx resource wrapper.
func NewTx(client resource_client.ReferenceCreator, ref resource_client.ResourceRef, readOnly bool) (*Tx, error) {
	// Wrap the transaction resource with its World state interface.
	ws, err := NewWorldState(client, ref, readOnly)
	if err != nil {
		return nil, err
	}

	// Obtain the transaction client for commit and discard operations.
	srpcClient, err := ref.GetClient()
	if err != nil {
		return nil, err
	}

	return &Tx{
		WorldState: ws,
		txService:  NewSRPCTxResourceServiceClient(srpcClient),
	}, nil
}

// Commit commits the transaction.
// After commit, the transaction should be discarded and its resource released.
// Commit waits for the server's durable publication, not merely admission. A
// concurrent Engine.NewTransaction may prepare the next revision after this
// transaction seals but before this call completes. Keep every outstanding
// Commit result and join them before reporting success.
//
// A ctx that is already done returns its error and writes nothing. The request
// ignores ctx's cancellation from the call on, because canceling an RPC does
// not roll back an admitted write: a caller's deadline never abandons a commit
// that started, and a nil result means the write is placed. A write opened with
// world.WithReruns may wait for the writer first, until world.CommitWait(ctx)
// ends, and then returns its error and has written nothing. Closing the
// transport still ends the call, and its outcome is then unknown.
//
// A commit rejected because another writer advanced the World returns an error
// world.IsSuperseded matches. The caller may retry from a new transaction. A
// commit whose tree references a block the Volume does not hold returns an
// error matching block.ErrRootNotHeld. Both are *CommitRefusal.
func (tx *Tx) Commit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if tx.reruns {
		return CommitRemoteFork(ctx, tx.txService)
	}
	return CommitRemote(ctx, tx.txService)
}

// CommitRemote commits the transaction svc controls and returns its result:
// nil when the commit published, a *CommitRefusal for a typed refusal, and
// otherwise the RPC error. It is the only reader of CommitResponse. The request
// ignores ctx's cancellation, so a caller's deadline never abandons a commit
// that started. The server discards the transaction after every CommitTx,
// refused or not, so a retry needs a new transaction.
func CommitRemote(ctx context.Context, svc SRPCTxResourceServiceClient) error {
	resp, err := svc.CommitTx(context.WithoutCancel(ctx), &CommitRequest{KnownErrorCode: KnownErrorCode})
	if err != nil {
		return err
	}
	return commitResponseError(resp)
}

// CommitRemoteFork is CommitRemote for a write opened as one that reruns, which
// may run on a fork and then waits for the writer in its commit. When
// world.CommitWait(ctx) ends first, it tells the server to give up that wait. A
// write that has the writer, and a server built before EndCommitWait, commit all
// the same. It waits for the commit's own answer, so its result is known: the
// wait's error when the commit wrote nothing, and nil when it landed.
func CommitRemoteFork(ctx context.Context, svc SRPCTxResourceServiceClient) error {
	// End the server's wait beside the commit once the caller stops waiting.
	wait := world.CommitWait(ctx)
	endCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(wait, func() { _, _ = svc.EndCommitWait(endCtx, &EndCommitWaitRequest{}) })
	defer stop()

	// Report the wait's end over the refusal it caused. A server that relays
	// its own client's commit passes the refusal on, since that client holds the
	// error to report.
	err := CommitRemote(ctx, svc)
	if wait.Err() != nil && !errors.Is(context.Cause(wait), world.ErrCommitWaitEnded) &&
		world.IsSuperseded(err) && !errors.Is(err, world.ErrDurabilityUnknown) {
		return wait.Err()
	}
	return err
}

// Discard discards the transaction without committing changes.
// Always call this when done with the transaction.
func (tx *Tx) Discard(ctx context.Context) error {
	_, err := tx.txService.Discard(ctx, &DiscardRequest{})
	return err
}
