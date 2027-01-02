package provider_local

import (
	"errors"
	"strconv"
	"testing"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/sobject"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// TestQueueJoinRequestLimit256 verifies that pending join requests are capped
// at MaxJoinRequests (256), while allowing an already-queued peer to replace
// its own request and rejecting empty responder peer IDs.
func TestQueueJoinRequestLimit256(t *testing.T) {
	// Construct a SharedObject backed by an in-memory object store.
	ctx := t.Context()
	so := &SharedObject{
		tkr:          &sobjectTracker{id: "so-limit"},
		objStore:     store_kvtx_inmem.NewStore(),
		joinRequests: ccontainer.NewCContainer(&sobject.SOJoinRequestList{}),
	}

	// Reject a request with an empty responder peer ID.
	if err := so.QueueJoinRequest(ctx, &sobject.SOJoinResponse{}, nil); err == nil {
		t.Fatal("QueueJoinRequest accepted empty responder peer ID")
	}

	// Fill the queue up to MaxJoinRequests distinct peers.
	for i := range MaxJoinRequests {
		req := &sobject.SOJoinResponse{
			InviteId:        "inv-1",
			ResponderPeerId: "peer-" + strconv.Itoa(i),
		}
		if err := so.QueueJoinRequest(ctx, req, nil); err != nil {
			t.Fatalf("QueueJoinRequest[%d]: %v", i, err)
		}
	}
	if got := len(so.GetJoinRequestsCtr().GetValue().GetRequests()); got != MaxJoinRequests {
		t.Fatalf("queued count = %d, want %d", got, MaxJoinRequests)
	}

	// Reject a 257th distinct peer with ErrTooManyJoinRequests.
	overflow := &sobject.SOJoinResponse{
		InviteId:        "inv-1",
		ResponderPeerId: "peer-overflow",
	}
	if err := so.QueueJoinRequest(ctx, overflow, nil); !errors.Is(err, ErrTooManyJoinRequests) {
		t.Fatalf("overflow QueueJoinRequest err = %v, want ErrTooManyJoinRequests", err)
	}

	// Allow an already-queued peer to replace its own request even at capacity.
	updated := &sobject.SOJoinResponse{
		InviteId:        "inv-2",
		ResponderPeerId: "peer-0",
	}
	if err := so.QueueJoinRequest(ctx, updated, nil); err != nil {
		t.Fatalf("replacing existing peer at cap failed: %v", err)
	}
	if got := len(so.GetJoinRequestsCtr().GetValue().GetRequests()); got != MaxJoinRequests {
		t.Fatalf("queued count after replacement = %d, want %d", got, MaxJoinRequests)
	}

	// Withdrawing one peer opens a slot for the previously rejected peer.
	if err := so.WithdrawJoinRequest(ctx, "peer-0"); err != nil {
		t.Fatalf("WithdrawJoinRequest: %v", err)
	}
	if err := so.QueueJoinRequest(ctx, overflow, nil); err != nil {
		t.Fatalf("QueueJoinRequest after withdrawal failed: %v", err)
	}
}
