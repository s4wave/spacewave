//go:build !js

package spacewave_cli

import (
	"context"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

type fakeProcessBindingContents struct {
	s4wave_space.SRPCSpaceContentsResourceServiceClient
	calls []*s4wave_space.SetProcessBindingRequest
}

func (f *fakeProcessBindingContents) SetProcessBinding(
	_ context.Context,
	req *s4wave_space.SetProcessBindingRequest,
) (*s4wave_space.SetProcessBindingResponse, error) {
	f.calls = append(f.calls, req)
	return &s4wave_space.SetProcessBindingResponse{}, nil
}

func TestSetForgeWorkerProcessBinding(t *testing.T) {
	// Build a World containing one Worker linked to ownerPeer.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ownerPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	otherPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ownerKeypair, err := identity.NewKeypair(ownerPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = forge_worker.CreateWorker(
		ctx,
		tb.WorldState,
		"worker/local",
		"local",
		[]*identity.Keypair{ownerKeypair},
		tb.Volume.GetPeerID(),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("missing worker key refused", func(t *testing.T) {
		// Enabling a missing Worker must fail without calling SetProcessBinding.
		contents := &fakeProcessBindingContents{}
		err := setForgeWorkerProcessBinding(ctx, tb.WorldState, contents, "worker/missing", ownerPeer.GetPeerID().String(), true)
		if err == nil {
			t.Fatal("expected error for missing Worker key")
		}
		if len(contents.calls) != 0 {
			t.Fatalf("SetProcessBinding called %d times, want 0", len(contents.calls))
		}
	})

	t.Run("worker belonging to another session peer refused", func(t *testing.T) {
		// Enabling a Worker linked to a different peer must fail without calling SetProcessBinding.
		contents := &fakeProcessBindingContents{}
		err := setForgeWorkerProcessBinding(ctx, tb.WorldState, contents, "worker/local", otherPeer.GetPeerID().String(), true)
		if err == nil || !strings.Contains(err.Error(), "not linked") {
			t.Fatalf("err = %v, want not-linked error", err)
		}
		if len(contents.calls) != 0 {
			t.Fatalf("SetProcessBinding called %d times, want 0", len(contents.calls))
		}
	})

	t.Run("valid worker owned by session peer enabled", func(t *testing.T) {
		// Enabling a Worker linked to this session peer must persist the binding.
		contents := &fakeProcessBindingContents{}
		err := setForgeWorkerProcessBinding(ctx, tb.WorldState, contents, "worker/local", ownerPeer.GetPeerID().String(), true)
		if err != nil {
			t.Fatalf("setForgeWorkerProcessBinding: %v", err)
		}
		if len(contents.calls) != 1 {
			t.Fatalf("SetProcessBinding called %d times, want 1", len(contents.calls))
		}
		req := contents.calls[0]
		if req.GetObjectKey() != "worker/local" || req.GetTypeId() != forge_worker.WorkerTypeID || !req.GetApproved() {
			t.Fatalf("unexpected request: %+v", req)
		}
	})

	t.Run("stop-worker disables binding without lookup", func(t *testing.T) {
		// Disabling a stale binding must proceed even when the Worker is gone.
		contents := &fakeProcessBindingContents{}
		var ws world.WorldState
		if err := setForgeWorkerProcessBinding(ctx, ws, contents, "worker/missing", "", false); err != nil {
			t.Fatalf("setForgeWorkerProcessBinding(false): %v", err)
		}
		if len(contents.calls) != 1 || contents.calls[0].GetApproved() {
			t.Fatalf("unexpected calls: %+v", contents.calls)
		}
	})
}
