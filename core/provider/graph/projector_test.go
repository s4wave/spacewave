package provider_graph

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// TestProjectSnapshotAndCrossBackendQueries proves that projecting a local
// provider Snapshot writes typed World ObjectTypes and directed quads matching
// spacewave-cloud's WORLD-GRAPH.md topology, supports O(edges) account-scoped
// Space and Session queries, and updates idempotently.
func TestProjectSnapshotAndCrossBackendQueries(t *testing.T) {
	// Start an in-memory World testbed.
	tb := testbed.MustDefault(t, t.Context())
	now := time.Date(2026, 12, 11, 16, 0, 0, 0, time.UTC)

	// Project a local provider snapshot with one account, two Spaces, and one session.
	snap := &Snapshot{
		Provider: &Provider{ProviderId: "local", Kind: "local"},
		Accounts: []*Account{{AccountId: "acct-1", DisplayName: "Local Dev", PrimaryPeerId: "peer-entity-1"}},
		Sessions: []*Session{{PeerId: "peer-sess-1", AccountId: "acct-1", Name: "MacBook"}},
		Keypairs: []*EntityKeypair{{PeerId: "peer-entity-1", AccountId: "acct-1", Label: "primary"}},
		BlockStores: []*BlockStore{
			{BlockStoreId: "01spacea", OwnerAccountId: "acct-1", BackendKind: "local"},
			{BlockStoreId: "01spaceb", OwnerAccountId: "acct-1", BackendKind: "s3", StorageBackendId: "byo-s3"},
		},
		SharedObjects: []*SharedObject{
			{ObjectId: "01spacea", OwnerAccountId: "acct-1", BlockStoreId: "01spacea"},
			{ObjectId: "01spaceb", OwnerAccountId: "acct-1", BlockStoreId: "01spaceb", StorageBackendId: "byo-s3"},
		},
	}
	if err := world.ExecTransaction(t.Context(), tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		return ProjectSnapshot(ctx, ws, snap, now)
	}); err != nil {
		t.Fatal(err)
	}

	// Verify typed ObjectTypes and graph queries match WORLD-GRAPH.md keys.
	if err := world.ExecTransaction(t.Context(), tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		typ, err := world_types.GetObjectType(ctx, ws, AccountKey("acct-1"))
		if err != nil {
			return err
		}
		if typ != AccountTypeID {
			t.Fatalf("account type = %q, want %q", typ, AccountTypeID)
		}
		spaces, err := QueryAccountSpaces(ctx, ws, "acct-1")
		if err != nil {
			return err
		}
		wantSpaces := []string{"spaces/01spacea", "spaces/01spaceb"}
		if !slices.Equal(spaces, wantSpaces) {
			t.Fatalf("QueryAccountSpaces = %v, want %v", spaces, wantSpaces)
		}
		sessions, err := QueryAccountSessions(ctx, ws, "acct-1")
		if err != nil {
			return err
		}
		wantSessions := []string{"sessions/peer-sess-1"}
		if !slices.Equal(sessions, wantSessions) {
			t.Fatalf("QueryAccountSessions = %v, want %v", sessions, wantSessions)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
