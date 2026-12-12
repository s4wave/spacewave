//go:build !js

package resource_world

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// failingWriteEngine returns a configured error when opening a write transaction.
type failingWriteEngine struct {
	world.Engine
	// err is the error returned from write NewTransaction calls.
	err error
}

// NewTransaction returns err for write transactions and delegates reads.
func (e *failingWriteEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	if write {
		return nil, e.err
	}
	return e.Engine.NewTransaction(ctx, false)
}

// TestWorldResourceRPCErrorCodesPreserveWrappedIdentity verifies that
// ErrReplayWaits, ErrDurabilityUnknown, and ErrSuperseded preserve both their
// errors.Is identity and wrapped custom text across the World resource SRPC
// boundary.
func TestWorldResourceRPCErrorCodesPreserveWrappedIdentity(t *testing.T) {
	// Set up a backing World testbed.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	cases := []struct {
		name     string
		sentinel error
		wrapped  error
	}{
		{"replay waits", sobject.ErrReplayWaits, fmt.Errorf("replay waiting at seqno 12: %w", sobject.ErrReplayWaits)},
		{"durability unknown", world.ErrDurabilityUnknown, fmt.Errorf("storage ack lost during flush: %w", world.ErrDurabilityUnknown)},
		{"superseded", world.ErrSuperseded, fmt.Errorf("head advanced past base seqno 7: %w", world.ErrSuperseded)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Exercise ExecuteWorldBatch over an SRPC pipe.
			eng := &failingWriteEngine{Engine: tb.Engine, err: tc.wrapped}
			engineRes := NewMount(tb.Logger, tb.Bus, nil).NewEngineResource(eng, nil)
			defer engineRes.Close()
			client := s4wave_world.NewSRPCEngineResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(engineRes.GetMux()))))

			// Verify ExecuteWorldBatch preserves both sentinel identity and custom wrapped text.
			batchResp, err := client.ExecuteWorldBatch(ctx, &s4wave_world.ExecuteWorldBatchRequest{
				KnownErrorCode: s4wave_world.KnownErrorCode,
				Mutations: []*s4wave_world.WorldMutation{
					{Mutation: &s4wave_world.WorldMutation_CreateObject{CreateObject: &s4wave_world.CreateObjectRequest{ObjectKey: "wrapped-batch"}}},
				},
			})
			if err != nil {
				t.Fatalf("ExecuteWorldBatch RPC error = %v, want in-band error_codes", err)
			}
			batchErr := batchResp.GetError()
			if !errors.Is(batchErr, tc.sentinel) {
				t.Fatalf("ExecuteWorldBatch error = %v, want errors.Is(%v)", batchErr, tc.sentinel)
			}
			if batchErr.Error() != tc.wrapped.Error() {
				t.Fatalf("ExecuteWorldBatch message = %q, want %q", batchErr.Error(), tc.wrapped.Error())
			}

			// Verify WorldStateResource.DeleteObject over SRPC preserves identity and wrapped text.
			wsRes := NewMount(tb.Logger, tb.Bus, nil).NewWorldStateResource(world.NewEngineWorldState(eng, true))
			defer wsRes.Close()
			wsClient := s4wave_world.NewSRPCWorldStateResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(wsRes.GetMux()))))
			delResp, err := wsClient.DeleteObject(ctx, &s4wave_world.DeleteObjectRequest{
				ObjectKey:      "wrapped-delete",
				KnownErrorCode: s4wave_world.KnownErrorCode,
			})
			if err != nil {
				t.Fatalf("DeleteObject RPC error = %v, want in-band error_codes", err)
			}
			delErr := s4wave_world.ErrorFromCodes(delResp.GetErrorMessage(), delResp.GetErrorCodes())
			if !errors.Is(delErr, tc.sentinel) {
				t.Fatalf("DeleteObject error = %v, want errors.Is(%v)", delErr, tc.sentinel)
			}
			if delErr.Error() != tc.wrapped.Error() {
				t.Fatalf("DeleteObject message = %q, want %q", delErr.Error(), tc.wrapped.Error())
			}

			// Verify TxResource.CommitTx over SRPC preserves identity and wrapped text for commit errors.
			if tc.sentinel == sobject.ErrReplayWaits {
				return
			}
			wtx, err := tb.Engine.NewTransaction(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			txRes := NewMount(tb.Logger, tb.Bus, nil).NewTxResource(&failedCommitTx{Tx: wtx, err: tc.wrapped}, nil)
			defer txRes.Release()
			txClient := s4wave_world.NewSRPCTxResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(txRes.mux))))
			commitErr := s4wave_world.CommitRemote(ctx, txClient)
			if !errors.Is(commitErr, tc.sentinel) {
				t.Fatalf("CommitTx error = %v, want errors.Is(%v)", commitErr, tc.sentinel)
			}
			if commitErr.Error() != tc.wrapped.Error() {
				t.Fatalf("CommitTx message = %q, want %q", commitErr.Error(), tc.wrapped.Error())
			}
		})
	}
}
