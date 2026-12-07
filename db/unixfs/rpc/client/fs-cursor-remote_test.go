package unixfs_rpc_client

import (
	"context"
	"errors"
	"testing"

	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
)

func TestGetCursorOpsRejectsConcurrentRelease(t *testing.T) {
	// Prepare a client whose cursor is released during the operations request.
	nodeType := unixfs_block.NodeType_NodeType_FILE
	serviceClient := &testFSCursorServiceClient{
		opsResponse: &unixfs_rpc.GetCursorOpsResponse{
			OpsHandleId: 9,
			Name:        "asset.mjs",
			NodeType:    nodeType,
		},
	}
	client := &FSCursorClient{
		client:  serviceClient,
		cursors: make(map[uint64][]*remoteFSCursor),
	}
	client.remoteFSCursor = newRemoteFSCursor(client, 1)
	currentCursor := client.ingestCursorLocked(7)
	serviceClient.onGetCursorOps = func() {
		currentCursor.released.Store(true)
	}

	// Request operations while the service releases the cursor.
	ops, err := currentCursor.GetCursorOps(t.Context())

	// Verify concurrent release returns an error without exposing operations.
	if !errors.Is(err, unixfs_errors.ErrReleased) {
		t.Fatalf("expected released cursor error, got %v", err)
	}
	if ops != nil {
		t.Fatal("released cursor returned operations")
	}
}

type testFSCursorServiceClient struct {
	unixfs_rpc.SRPCFSCursorServiceClient
	opsResponse    *unixfs_rpc.GetCursorOpsResponse
	onGetCursorOps func()
}

func (c *testFSCursorServiceClient) GetCursorOps(
	context.Context,
	*unixfs_rpc.GetCursorOpsRequest,
) (*unixfs_rpc.GetCursorOpsResponse, error) {
	if c.onGetCursorOps != nil {
		c.onGetCursorOps()
	}
	return c.opsResponse, nil
}
