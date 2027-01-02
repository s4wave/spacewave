package client

import (
	"context"
	"io"
	"testing"
	"time"

	bifrost_api "github.com/s4wave/spacewave/net/daemon/api"
	pubsub_api "github.com/s4wave/spacewave/net/pubsub/api"
)

// endedClient is a daemon client whose subscriptions end at once.
type endedClient struct {
	bifrost_api.BifrostAPIClient
}

// Subscribe returns an ended stream.
func (endedClient) Subscribe(context.Context) (pubsub_api.SRPCPubSubService_SubscribeClient, error) {
	return endedStream{}, nil
}

// endedStream is a subscription stream that the daemon closed.
type endedStream struct {
	pubsub_api.SRPCPubSubService_SubscribeClient
}

// Send accepts the request.
func (endedStream) Send(*pubsub_api.SubscribeRequest) error { return nil }

// Recv reports the end of the stream.
func (endedStream) Recv() (*pubsub_api.SubscribeResponse, error) { return nil, io.EOF }

// TestRunSubscribeReturnsWhenStreamEnds checks that the command ends with the
// daemon's stream rather than spinning on it.
func TestRunSubscribeReturnsWhenStreamEnds(t *testing.T) {
	// Subscribe through a daemon that closes the stream.
	args := &ClientArgs{ctx: t.Context()}
	args.SetClient(endedClient{})
	args.SubscribeConf.PeerId = "test"
	done := make(chan error, 1)
	go func() { done <- args.RunSubscribe(nil) }()

	// The command returns.
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the command is still running after its stream ended")
	}
}
