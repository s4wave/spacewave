package resource_space

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/testbed"
)

// stubSharedObjectState implements sobject.SharedObjectStateSnapshot for CheckSpaceWriter tests.
type stubSharedObjectState struct {
	sobject.SharedObjectStateSnapshot
	participant *sobject.SOParticipantConfig
	err         error
}

// GetParticipantConfigForPeer returns the configured stub participant or error.
func (s *stubSharedObjectState) GetParticipantConfigForPeer(_ context.Context, _ string) (*sobject.SOParticipantConfig, error) {
	return s.participant, s.err
}

// stubSharedObject implements sobject.SharedObject for CheckSpaceWriter tests.
type stubSharedObject struct {
	sobject.SharedObject
	peerID   peer.ID
	state    sobject.SharedObjectStateSnapshot
	stateErr error
}

// GetPeerID returns the configured local peer ID.
func (s *stubSharedObject) GetPeerID() peer.ID { return s.peerID }

// GetSharedObjectState returns the configured stub SharedObjectStateSnapshot or error.
func (s *stubSharedObject) GetSharedObjectState(_ context.Context) (sobject.SharedObjectStateSnapshot, error) {
	return s.state, s.stateErr
}

// stubSpaceBody implements space.SpaceSharedObjectBody with a controllable SharedObject.
type stubSpaceBody struct {
	space.SpaceSharedObjectBody
	sharedObj sobject.SharedObject
	spaceID   string
	engineID  string
}

// GetSharedObject returns the stub SharedObject.
func (b *stubSpaceBody) GetSharedObject() sobject.SharedObject { return b.sharedObj }

// GetSharedObjectRef returns a SharedObjectRef carrying b.spaceID.
func (b *stubSpaceBody) GetSharedObjectRef() *sobject.SharedObjectRef {
	return &sobject.SharedObjectRef{BlockStoreId: "shared-store", ProviderResourceRef: &provider.ProviderResourceRef{Id: b.spaceID}}
}

// GetWorldEngineID returns b.engineID for caller binding checks.
func (b *stubSpaceBody) GetWorldEngineID() string { return b.engineID }

// TestCheckSpaceWriterFailsClosedOnNilStateAndParticipant proves P0-4: when a
// SharedObject is mounted, CheckSpaceWriter refuses writes if state is nil,
// participant is nil, role is READER/UNKNOWN, sessionPeerID is empty, or the
// plugin caller is bound to a different Space, admitting only WRITER/OWNER.
func TestCheckSpaceWriterFailsClosedOnNilStateAndParticipant(t *testing.T) {
	// Generate a valid peer ID via the in-memory testbed.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	localPeer := tb.Volume.GetPeerID()

	newResource := func(so sobject.SharedObject, sessionPeer string) *SpaceResource {
		body := &stubSpaceBody{
			sharedObj: so,
			spaceID:   "fixture-space-p04",
			engineID:  "engine-p04",
		}
		return NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sessionPeer)
	}

	// 1. Nil SharedObjectState (without error) must fail closed.
	resNilState := newResource(&stubSharedObject{peerID: localPeer, state: nil}, localPeer.String())
	if _, err := resNilState.CheckSpaceWriter(ctx); err == nil || !strings.Contains(err.Error(), "state is unavailable") {
		t.Fatalf("nil SharedObjectState expected fail-closed error, got %v", err)
	}

	// 2. Nil participant (without error) must fail closed.
	resNilParticipant := newResource(&stubSharedObject{
		peerID: localPeer,
		state:  &stubSharedObjectState{participant: nil},
	}, localPeer.String())
	if _, err := resNilParticipant.CheckSpaceWriter(ctx); err == nil || !strings.Contains(err.Error(), "not a registered participant") {
		t.Fatalf("nil participant expected fail-closed error, got %v", err)
	}

	// 3. READER and UNKNOWN roles must fail closed.
	for _, role := range []sobject.SOParticipantRole{
		sobject.SOParticipantRole_SOParticipantRole_UNKNOWN,
		sobject.SOParticipantRole_SOParticipantRole_READER,
	} {
		resRole := newResource(&stubSharedObject{
			peerID: localPeer,
			state: &stubSharedObjectState{
				participant: &sobject.SOParticipantConfig{Role: role},
			},
		}, localPeer.String())
		if _, err := resRole.CheckSpaceWriter(ctx); err == nil || !strings.Contains(err.Error(), "cannot write") {
			t.Fatalf("role %s expected fail-closed error, got %v", role, err)
		}
	}

	// 4. Empty sessionPeerID and cross-Space plugin callers must fail closed.
	resNoSession := newResource(&stubSharedObject{
		peerID: localPeer,
		state: &stubSharedObjectState{
			participant: &sobject.SOParticipantConfig{Role: sobject.SOParticipantRole_SOParticipantRole_WRITER},
		},
	}, "")
	if _, err := resNoSession.CheckSpaceWriter(ctx); err == nil {
		t.Fatal("empty sessionPeerID expected error")
	}

	resWriter := newResource(&stubSharedObject{
		peerID: localPeer,
		state: &stubSharedObjectState{
			participant: &sobject.SOParticipantConfig{Role: sobject.SOParticipantRole_SOParticipantRole_WRITER},
		},
	}, localPeer.String())
	crossSpaceCtx := bldr_plugin.WithPluginCaller(ctx, &bldr_plugin.PluginCaller{
		PluginId:   "foreign/plugin",
		BindingKey: "engine-other",
		HostSet:    false,
	})
	if _, err := resWriter.CheckSpaceWriter(crossSpaceCtx); err == nil {
		t.Fatal("cross-Space plugin caller expected error")
	}

	// 5. WRITER and OWNER roles on an authorized caller succeed.
	for _, role := range []sobject.SOParticipantRole{
		sobject.SOParticipantRole_SOParticipantRole_WRITER,
		sobject.SOParticipantRole_SOParticipantRole_OWNER,
	} {
		resOK := newResource(&stubSharedObject{
			peerID: localPeer,
			state: &stubSharedObjectState{
				participant: &sobject.SOParticipantConfig{Role: role},
			},
		}, localPeer.String())
		gotPeer, err := resOK.CheckSpaceWriter(ctx)
		if err != nil || gotPeer != localPeer {
			t.Fatalf("role %s expected success with peer %s, got peer=%s err=%v", role, localPeer, gotPeer, err)
		}
	}
}

// TestSpaceIDUsesProviderRef checks that a shared store cannot confer Space consent.
func TestSpaceIDUsesProviderRef(t *testing.T) {
	for _, id := range []string{"space-a", "space-b", ""} {
		r := &SpaceResource{space: &stubSpaceBody{spaceID: id}}
		if got := r.GetSpaceID(); got != id {
			t.Fatalf("provider id %q: got %q", id, got)
		}
	}
}

// TestSpaceResourceCloseRunsRegistrarHooksInReverseOrderAndIdempotently verifies
// that SpaceResource.Close invokes registrar OnClose hooks once in LIFO order,
// runs late OnClose registrations immediately, and cleans up earlier hooks when
// a subsequent registrar fails during construction.
func TestSpaceResourceCloseRunsRegistrarHooksInReverseOrderAndIdempotently(t *testing.T) {
	// Register two SpaceServiceRegistrars that attach OnClose hooks in order.
	var order []string
	unregFirst := RegisterSpaceServiceRegistrar(func(r *SpaceResource, _ srpc.Mux) error {
		r.OnClose(func() { order = append(order, "first") })
		return nil
	})
	defer unregFirst()
	unregSecond := RegisterSpaceServiceRegistrar(func(r *SpaceResource, _ srpc.Mux) error {
		r.OnClose(func() { order = append(order, "second") })
		return nil
	})
	defer unregSecond()

	// Construct a SpaceResource and verify Close runs hooks once in LIFO order.
	res := NewSpaceResource(nil, nil, &stubSpaceBody{spaceID: "space-close-order"})
	if len(order) != 0 {
		t.Fatalf("hooks ran before Close: %v", order)
	}
	res.Close()
	res.Close()
	if !slices.Equal(order, []string{"second", "first"}) {
		t.Fatalf("Close hook order = %v, want [second first]", order)
	}

	// Verify an OnClose hook registered after Close runs immediately once.
	res.OnClose(func() { order = append(order, "late") })
	if !slices.Equal(order, []string{"second", "first", "late"}) {
		t.Fatalf("late OnClose order = %v, want [second first late]", order)
	}

	// Verify partial registration failure in apply still closes earlier hooks.
	reg := &spaceServiceRegistry{}
	var partial []string
	reg.register(func(r *SpaceResource, _ srpc.Mux) error {
		r.OnClose(func() { partial = append(partial, "early") })
		return nil
	})
	wantErr := errors.New("boom")
	reg.register(func(_ *SpaceResource, _ srpc.Mux) error {
		return wantErr
	})
	partialRes := &SpaceResource{space: &stubSpaceBody{spaceID: "space-partial"}}
	if err := reg.apply(partialRes, srpc.NewMux()); !errors.Is(err, wantErr) {
		t.Fatalf("apply error = %v, want %v", err, wantErr)
	}
	if !slices.Equal(partial, []string{"early"}) {
		t.Fatalf("partial registration cleanup = %v, want [early]", partial)
	}
}
