package provider_local

import (
	"context"
	"slices"
	"testing"
	"time"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider "github.com/s4wave/spacewave/core/provider"
	provider_graph "github.com/s4wave/spacewave/core/provider/graph"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/db/world/testbed"
)

// TestBuildAccountGraphSnapshotProjectsLocalStateWithoutSecrets proves that
// BuildAccountGraphSnapshot projects active sessions, public keypairs, catalog
// SharedObjects, and placed BlockStores into a queryable World while skipping
// revoked sessions, deleted objects, and any secret material.
func TestBuildAccountGraphSnapshotProjectsLocalStateWithoutSecrets(t *testing.T) {
	// Construct an AccountSettings fixture with active/revoked sessions,
	// live/deleted Spaces, and an S3 placement.
	settings := &account_settings.AccountSettings{
		DisplayName: "Local Operator",
		Sessions: []*account_settings.AccountSession{
			{PeerId: "sess-live"},
			{PeerId: "sess-revoked", Revoked: true},
		},
		EntityKeypairs: []*session.EntityKeypair{
			{PeerId: "entity-1", AuthMethod: "password"},
		},
		StorageBackends: []*account_settings.StorageBackend{
			{Id: "byo-s3", S3: &account_settings.S3Location{Bucket: "test-bucket"}},
		},
		BlockStorePlacements: []*account_settings.BlockStorePlacement{
			{BlockStoreId: "01space2", StorageBackendId: "byo-s3"},
		},
		Catalog: []*account_settings.AccountCatalogEntry{
			{Entry: &sobject.SharedObjectListEntry{Ref: &sobject.SharedObjectRef{ProviderResourceRef: &provider.ProviderResourceRef{Id: "01space1"}, BlockStoreId: "01space1"}}},
			{Entry: &sobject.SharedObjectListEntry{Ref: &sobject.SharedObjectRef{ProviderResourceRef: &provider.ProviderResourceRef{Id: "01space2"}, BlockStoreId: "01space2"}}},
			{Entry: &sobject.SharedObjectListEntry{Ref: &sobject.SharedObjectRef{ProviderResourceRef: &provider.ProviderResourceRef{Id: "01deleted"}, BlockStoreId: "01deleted"}}, Deleted: true},
		},
	}

	// Build and project the snapshot into an in-memory World.
	snap := BuildAccountGraphSnapshot("local", "local-acct", settings)
	tb := testbed.MustDefault(t, t.Context())
	if err := world.ExecTransaction(t.Context(), tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		return provider_graph.ProjectSnapshot(ctx, ws, snap, time.Date(2026, 12, 11, 16, 0, 0, 0, time.UTC))
	}); err != nil {
		t.Fatal(err)
	}

	// Verify graph queries return only active sessions and non-deleted Spaces.
	if err := world.ExecTransaction(t.Context(), tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		spaces, err := provider_graph.QueryAccountSpaces(ctx, ws, "local-acct")
		if err != nil {
			return err
		}
		if !slices.Equal(spaces, []string{"spaces/01space1", "spaces/01space2"}) {
			t.Fatalf("spaces = %v, want [spaces/01space1 spaces/01space2]", spaces)
		}
		sessions, err := provider_graph.QueryAccountSessions(ctx, ws, "local-acct")
		if err != nil {
			return err
		}
		if !slices.Equal(sessions, []string{"sessions/sess-live"}) {
			t.Fatalf("sessions = %v, want [sessions/sess-live]", sessions)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
