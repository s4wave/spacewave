package session_controller_test

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	"github.com/s4wave/spacewave/testbed"
)

// TestRegisterSessionSetsCreatedAt verifies that RegisterSession injects
// created_at when the caller provides zero.
func TestRegisterSessionSetsCreatedAt(t *testing.T) {
	// Establish the context for Session creation and registration.
	ctx := context.Background()

	// Start the testbed that supplies the Session storage volume.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Read the peer identity used by the local provider.
	peerID := tb.Volume.GetPeerID()

	// Register the Session and local provider controller factories.
	tb.StaticResolver.AddFactory(session_controller.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))

	// Load the Session controller against the testbed volume.
	_, sessCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&session_controller.Config{
		VolumeId: tb.EngineVolumeID,
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sessCtrlRef.Release()

	// Load the local provider against the testbed peer and storage.
	providerID := "local"
	_, provCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: providerID,
		PeerId:     peerID.String(),
		StorageId:  tb.StorageID,
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer provCtrlRef.Release()

	// Acquire the local provider for creating Session references.
	prov, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, providerID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer provRef.Release()

	// Create the first local account and Session reference.
	localProv := prov.(*provider_local.Provider)
	sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}

	// Acquire the Session controller that persists attachment metadata.
	sessCtrl, sessCtrlLookupRef, err := session.ExLookupSessionController(ctx, tb.Bus, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sessCtrlLookupRef.Release()

	// Register with metadata that omits CreatedAt.
	before := time.Now().UnixMilli()
	meta := &session.SessionMetadata{
		ProviderDisplayName: "Local",
		ProviderId:          "local",
		ProviderAccountId:   sessRef.GetProviderResourceRef().GetProviderAccountId(),
	}
	entry, err := sessCtrl.RegisterSession(ctx, sessRef, meta)
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now().UnixMilli()

	// Verify created_at was injected.
	stored, err := sessCtrl.GetSessionMetadata(ctx, entry.GetSessionIndex())
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil {
		t.Fatal("expected metadata, got nil")
	}
	if stored.GetCreatedAt() < before || stored.GetCreatedAt() > after {
		t.Fatalf("created_at %d not in range [%d, %d]", stored.GetCreatedAt(), before, after)
	}

	// Register a second session with explicit CreatedAt and verify it is
	// preserved.
	sessRef2, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	explicitTS := int64(1700000000000)
	meta2 := &session.SessionMetadata{
		ProviderDisplayName: "Local",
		ProviderId:          "local",
		ProviderAccountId:   sessRef2.GetProviderResourceRef().GetProviderAccountId(),
		CreatedAt:           explicitTS,
	}
	entry2, err := sessCtrl.RegisterSession(ctx, sessRef2, meta2)
	if err != nil {
		t.Fatal(err)
	}

	// Verify the second Session registration preserves its explicit creation time.
	stored2, err := sessCtrl.GetSessionMetadata(ctx, entry2.GetSessionIndex())
	if err != nil {
		t.Fatal(err)
	}
	if stored2.GetCreatedAt() != explicitTS {
		t.Fatalf("expected explicit created_at %d, got %d", explicitTS, stored2.GetCreatedAt())
	}
}

// TestRegisterSessionWakesMetadataWatchers registers a listed Session again
// with new metadata, as a repeated device link does. A watcher must wake and
// read the new metadata.
func TestRegisterSessionWakesMetadataWatchers(t *testing.T) {
	// Load the Session controller.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tb.StaticResolver.AddFactory(session_controller.NewFactory(tb.Bus))
	_, ctrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&session_controller.Config{VolumeId: tb.EngineVolumeID}), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ctrlRef.Release()
	ctrl, lookupRef, err := session.ExLookupSessionController(ctx, tb.Bus, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lookupRef.Release()

	// Register the Session and wait for its next change.
	ref := &session.SessionRef{ProviderResourceRef: &provider.ProviderResourceRef{Id: "session", ProviderId: "local", ProviderAccountId: "account"}}
	first, err := ctrl.RegisterSession(ctx, ref, &session.SessionMetadata{DisplayName: "old"})
	if err != nil {
		t.Fatal(err)
	}
	var changed <-chan struct{}
	ctrl.GetSessionBroadcast().HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) { changed = getWaitCh() })

	// Register it again under another name.
	again, err := ctrl.RegisterSession(ctx, ref, &session.SessionMetadata{DisplayName: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if again.GetSessionIndex() != first.GetSessionIndex() {
		t.Fatalf("index = %d, want %d", again.GetSessionIndex(), first.GetSessionIndex())
	}
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("the metadata changed without waking its watchers")
	}
}
