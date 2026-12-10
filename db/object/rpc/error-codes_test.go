package object_rpc_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/object"
	object_rpc "github.com/s4wave/spacewave/db/object/rpc"
	object_rpc_client "github.com/s4wave/spacewave/db/object/rpc/client"
	object_rpc_server "github.com/s4wave/spacewave/db/object/rpc/server"
	object_store "github.com/s4wave/spacewave/db/object/store"
	"github.com/s4wave/spacewave/db/tx"
)

// deleteErrorStore returns a configured error from DeleteObjectStore.
type deleteErrorStore struct {
	err error
}

// AccessObjectStore is unused in DeleteObjectStore error identity tests.
func (s *deleteErrorStore) AccessObjectStore(context.Context, string, func()) (object.ObjectStore, func(), error) {
	return nil, nil, errors.New("not implemented")
}

// DeleteObjectStore returns the configured error.
func (s *deleteErrorStore) DeleteObjectStore(context.Context, string) error {
	return s.err
}

// _ asserts deleteErrorStore implements object_store.Store.
var _ object_store.Store = (*deleteErrorStore)(nil)

// TestDeleteObjectStorePreservesErrorCodes verifies DeleteObjectStore carries starpc error codes across the RPC.
func TestDeleteObjectStorePreservesErrorCodes(t *testing.T) {
	// Connect an object-store RPC client and server over an in-process pipe.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clientPipe, serverPipe := net.Pipe()
	defer clientPipe.Close()
	defer serverPipe.Close()
	clientMp, err := srpc.NewMuxedConn(clientPipe, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	serverMp, err := srpc.NewMuxedConn(serverPipe, false, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Register the object-store service backed by a controllable delete store.
	store := &deleteErrorStore{}
	mux := srpc.NewMux()
	if err := object_rpc.SRPCRegisterObjectStore(mux, object_rpc_server.NewObjectStore(ctx, store)); err != nil {
		t.Fatal(err)
	}
	server := srpc.NewServer(mux)
	done := make(chan error, 1)
	go func() {
		done <- server.AcceptMuxedConn(ctx, serverMp)
	}()

	// Verify wrapped registered sentinels keep their identity across DeleteObjectStore.
	client := object_rpc_client.NewObjectStore(object_rpc.NewSRPCObjectStoreClient(srpc.NewClientWithMuxedConn(clientMp)))
	store.err = fmt.Errorf("delete failed: %w", tx.ErrNotWrite)
	err = client.DeleteObjectStore(ctx, "store-1")
	if !errors.Is(err, tx.ErrNotWrite) {
		t.Fatalf("expected errors.Is(err, tx.ErrNotWrite), got %v", err)
	}

	// Verify multi-sentinel error chains preserve every registered sentinel.
	store.err = fmt.Errorf("delete %w: %w", block.ErrUnavailable, tx.ErrNotWrite)
	err = client.DeleteObjectStore(ctx, "store-2")
	if !errors.Is(err, block.ErrUnavailable) || !errors.Is(err, tx.ErrNotWrite) {
		t.Fatalf("expected both block.ErrUnavailable and tx.ErrNotWrite, got %v", err)
	}

	// Verify unregistered errors preserve their message without false sentinel matches.
	store.err = errors.New("plain delete failure")
	err = client.DeleteObjectStore(ctx, "store-3")
	if err == nil || err.Error() != "plain delete failure" || errors.Is(err, tx.ErrNotWrite) {
		t.Fatalf("unexpected plain error result: %v", err)
	}

	// Verify a successful deletion returns nil.
	store.err = nil
	if err := client.DeleteObjectStore(ctx, "store-4"); err != nil {
		t.Fatalf("expected nil error on success, got %v", err)
	}

	// Shut down the RPC server cleanly.
	cancel()
	_ = clientPipe.Close()
	_ = serverPipe.Close()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, net.ErrClosed) {
		t.Fatalf("unexpected object store RPC server exit: %v", err)
	}
}
