package provider_spacewave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/kvtx/hashmap"
)

// TestHandleAccountSONotifyMetadataAppliesCaches patches the metadata cache and
// the list from a metadata event.
func TestHandleAccountSONotifyMetadataAppliesCaches(t *testing.T) {
	// Cache a list entry with the old name.
	acc := NewTestProviderAccount(t, "http://example.invalid")
	meta, err := space.NewSharedObjectMeta("Old Space")
	if err != nil {
		t.Fatalf("build old metadata: %v", err)
	}
	acc.soListCtr.SetValue(&sobject.SharedObjectList{})
	acc.cacheSharedObjectListEntry(&sobject.SharedObjectListEntry{
		Ref:    acc.buildSharedObjectRef("so-1"),
		Meta:   meta,
		Source: "cloud",
	})

	// Deliver a metadata event with the new name.
	acc.handleAccountSONotify(context.Background(), "so-1", &api.SONotifyEventPayload{
		ChangeType: "metadata",
		Metadata: &api.SpaceMetadataResponse{
			OwnerType:   sobject.OwnerTypeAccount,
			OwnerId:     "test-account",
			DisplayName: "New Space",
			ObjectType:  "space",
			PublicRead:  true,
		},
	})

	// Both caches carry the new name.
	metadata, err := acc.GetSharedObjectMetadata(context.Background(), "so-1")
	if err != nil {
		t.Fatalf("get metadata: %v", err)
	}
	if metadata.GetDisplayName() != "New Space" || !metadata.GetPublicRead() {
		t.Fatalf("unexpected metadata: %+v", metadata)
	}
	list := acc.soListCtr.GetValue()
	if list == nil || len(list.GetSharedObjects()) != 1 {
		t.Fatalf("expected cached shared object list entry, got %#v", list)
	}
	if got := getSharedObjectDisplayName(list.GetSharedObjects()[0].GetMeta()); got != "New Space" {
		t.Fatalf("unexpected patched list display name: %q", got)
	}
}

// newSOMetaTestServer answers every shared object metadata read with status
// and, when code is set, the cloud error code, and counts the reads.
func newSOMetaTestServer(t *testing.T, status int, code string, reads *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/meta") {
			http.NotFound(w, r)
			return
		}
		if reads != nil {
			reads.Add(1)
		}
		w.WriteHeader(status)
		if code != "" {
			body, err := (&api.ErrorResponse{Code: code, Message: code}).MarshalJSON()
			if err != nil {
				t.Errorf("marshal error response: %v", err)
				return
			}
			_, _ = w.Write(body)
		}
	}))
}

// cacheDeleteNoticeSO caches so-1's list entry, metadata, and a verified
// cache holding unpublished work, and returns that cache.
func cacheDeleteNoticeSO(t *testing.T, acc *ProviderAccount) *api.VerifiedSOStateCache {
	t.Helper()
	acc.objStore = hashmap.NewHashmapKvtx(hashmap.NewHashmap[[]byte]())
	meta, err := space.NewSharedObjectMeta("Noticed Space")
	if err != nil {
		t.Fatalf("build metadata: %v", err)
	}
	acc.soListCtr.SetValue(&sobject.SharedObjectList{})
	acc.cacheSharedObjectListEntry(&sobject.SharedObjectListEntry{
		Ref:    acc.buildSharedObjectRef("so-1"),
		Meta:   meta,
		Source: "cloud",
	})
	acc.SetSharedObjectMetadata("so-1", &api.SpaceMetadataResponse{
		OwnerType:   sobject.OwnerTypeAccount,
		OwnerId:     "test-account",
		DisplayName: "Noticed Space",
		ObjectType:  "space",
	})
	cache := &api.VerifiedSOStateCache{
		GenesisHash: []byte("genesis"),
		PendingPublication: &api.PendingSOPublication{
			Operations:            []*sobject.SOOperation{{Inner: []byte("unpublished write")}},
			FirstPendingUnixMilli: 1234,
		},
	}
	if err := acc.writeVerifiedSOStateCache(context.Background(), "so-1", cache, nil); err != nil {
		t.Fatalf("write verified cache: %v", err)
	}
	return cache
}

// TestHandleAccountSONotifyDeleteRemovesCaches drops an object whose deletion
// the cloud proves, with its pending work, from every cache.
func TestHandleAccountSONotifyDeleteRemovesCaches(t *testing.T) {
	ctx := context.Background()
	srv := newSOMetaTestServer(t, http.StatusForbidden, "rbac_denied", nil)
	defer srv.Close()
	acc := NewTestProviderAccount(t, srv.URL)
	cacheDeleteNoticeSO(t, acc)

	acc.handleAccountSONotify(ctx, "so-1", &api.SONotifyEventPayload{ChangeType: "delete"})

	// The metadata becomes a tombstone, the list entry leaves, and the
	// verified cache with its pending work is gone.
	if _, err := acc.GetSharedObjectMetadata(ctx, "so-1"); err != ErrSharedObjectMetadataDeleted {
		t.Fatalf("expected deleted metadata tombstone, got %v", err)
	}
	if list := acc.soListCtr.GetValue(); list == nil || len(list.GetSharedObjects()) != 0 {
		t.Fatalf("expected deleted shared object removed from list cache, got %#v", list)
	}
	if loaded, err := acc.loadVerifiedSOStateCache(ctx, "so-1"); err != nil || loaded != nil {
		t.Fatalf("expected verified cache dropped, got %v, %v", loaded, err)
	}
}

// TestHandleAccountSONotifyUnprovenDeleteKeepsPendingWork tries to lose
// pending unpublished work through delete notices the cloud does not back: a
// notice for a Space that still exists, a stale or replayed one delivered
// twice, one whose proof read is gated or fails, and one with no reachable
// cloud. Each must leave the verified cache, its pending work, the list entry
// and the metadata in place.
func TestHandleAccountSONotifyUnprovenDeleteKeepsPendingWork(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		code    string
		notices int
	}{
		{"space still exists", http.StatusOK, "", 1},
		{"replayed notice", http.StatusOK, "", 3},
		{"access gated", http.StatusForbidden, "subscription_required", 1},
		{"cloud error", http.StatusInternalServerError, "internal", 1},
		{"unreachable", 0, "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var reads atomic.Int32
			endpoint := "http://127.0.0.1:1"
			if tc.status != 0 {
				srv := newSOMetaTestServer(t, tc.status, tc.code, &reads)
				defer srv.Close()
				endpoint = srv.URL
			}
			acc := NewTestProviderAccount(t, endpoint)
			cache := cacheDeleteNoticeSO(t, acc)

			for range tc.notices {
				acc.handleAccountSONotify(ctx, "so-1", &api.SONotifyEventPayload{ChangeType: "delete"})
			}

			loaded, err := acc.loadVerifiedSOStateCache(ctx, "so-1")
			if err != nil || !loaded.EqualVT(cache) {
				t.Fatalf("pending work lost: cache %v, %v", loaded, err)
			}
			if _, err := acc.GetSharedObjectMetadata(ctx, "so-1"); err != nil {
				t.Fatalf("metadata dropped: %v", err)
			}
			if list := acc.soListCtr.GetValue(); len(list.GetSharedObjects()) != 1 {
				t.Fatalf("list entry dropped: %#v", list)
			}
			if tc.status != 0 && int(reads.Load()) != tc.notices {
				t.Fatalf("expected %d proof reads, got %d", tc.notices, reads.Load())
			}
		})
	}
}

// TestDeletedSOCacheKeepSwitch checks that SPACEWAVE_DELETED_SO_CACHE=keep
// restores the earlier behavior: a delete notice applies without a proof
// read, and the verified cache with its pending work stays.
func TestDeletedSOCacheKeepSwitch(t *testing.T) {
	t.Setenv("SPACEWAVE_DELETED_SO_CACHE", "keep")
	ctx := context.Background()
	var reads atomic.Int32
	srv := newSOMetaTestServer(t, http.StatusOK, "", &reads)
	defer srv.Close()
	acc := NewTestProviderAccount(t, srv.URL)
	cache := cacheDeleteNoticeSO(t, acc)

	acc.handleAccountSONotify(ctx, "so-1", &api.SONotifyEventPayload{ChangeType: "delete"})

	if _, err := acc.GetSharedObjectMetadata(ctx, "so-1"); err != ErrSharedObjectMetadataDeleted {
		t.Fatalf("expected deleted metadata tombstone, got %v", err)
	}
	if reads.Load() != 0 {
		t.Fatalf("expected no proof read, got %d", reads.Load())
	}
	loaded, err := acc.loadVerifiedSOStateCache(ctx, "so-1")
	if err != nil || !loaded.EqualVT(cache) {
		t.Fatalf("expected verified cache kept, got %v, %v", loaded, err)
	}
}

// TestHandleAccountSONotifyStateEventKeepsKnownCaches leaves both caches alone
// on a state event for a known object.
func TestHandleAccountSONotifyStateEventKeepsKnownCaches(t *testing.T) {
	// Cache the object's list entry and metadata.
	acc := NewTestProviderAccount(t, "http://example.invalid")
	meta, err := space.NewSharedObjectMeta("Known Space")
	if err != nil {
		t.Fatalf("build shared object metadata: %v", err)
	}
	acc.soListCtr.SetValue(&sobject.SharedObjectList{})
	acc.cacheSharedObjectListEntry(&sobject.SharedObjectListEntry{
		Ref:    acc.buildSharedObjectRef("so-1"),
		Meta:   meta,
		Source: "cloud",
	})
	acc.SetSharedObjectMetadata("so-1", &api.SpaceMetadataResponse{
		OwnerType:   sobject.OwnerTypeAccount,
		OwnerId:     "test-account",
		DisplayName: "Known Space",
		ObjectType:  "space",
	})

	// Deliver a state event.
	acc.handleAccountSONotify(context.Background(), "so-1", &api.SONotifyEventPayload{
		ChangeType: "op",
	})

	// Both caches still hold the object.
	metadata, err := acc.GetSharedObjectMetadata(context.Background(), "so-1")
	if err != nil {
		t.Fatalf("get metadata: %v", err)
	}
	if metadata.GetDisplayName() != "Known Space" {
		t.Fatalf("unexpected metadata display name: %q", metadata.GetDisplayName())
	}
	list := acc.soListCtr.GetValue()
	if list == nil || len(list.GetSharedObjects()) != 1 {
		t.Fatalf("expected known shared object to stay cached, got %#v", list)
	}
	if got := getSharedObjectDisplayName(list.GetSharedObjects()[0].GetMeta()); got != "Known Space" {
		t.Fatalf("unexpected list display name: %q", got)
	}
}

// TestHandleAccountSONotifyUnknownInvalidatesList refetches the list for an
// event about an unknown object.
func TestHandleAccountSONotifyUnknownInvalidatesList(t *testing.T) {
	// Count list invalidations.
	acc := NewTestProviderAccount(t, "http://example.invalid")
	var invalidated int
	acc.soListBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		acc.soListInvalidate = func() bool {
			invalidated++
			return true
		}
	})

	// An event about an unknown object invalidates the list once.
	acc.handleAccountSONotify(context.Background(), "so-unknown", &api.SONotifyEventPayload{
		ChangeType: "op",
	})
	if invalidated != 1 {
		t.Fatalf("expected one list invalidation, got %d", invalidated)
	}
}

// TestHandleAccountSONotifyAccessChangedInvalidatesList refetches the list when
// access to a known object changes.
func TestHandleAccountSONotifyAccessChangedInvalidatesList(t *testing.T) {
	// Cache the object's list entry.
	acc := NewTestProviderAccount(t, "http://example.invalid")
	meta, err := space.NewSharedObjectMeta("Known Space")
	if err != nil {
		t.Fatalf("build shared object metadata: %v", err)
	}
	acc.soListCtr.SetValue(&sobject.SharedObjectList{})
	acc.cacheSharedObjectListEntry(&sobject.SharedObjectListEntry{
		Ref:    acc.buildSharedObjectRef("so-1"),
		Meta:   meta,
		Source: "cloud",
	})

	// Count list invalidations.
	var invalidated int
	acc.soListBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		acc.soListInvalidate = func() bool {
			invalidated++
			return true
		}
	})

	// An access change invalidates the list once.
	acc.handleAccountSONotify(context.Background(), "so-1", &api.SONotifyEventPayload{
		ChangeType: "access_changed",
	})
	if invalidated != 1 {
		t.Fatalf("expected one list invalidation, got %d", invalidated)
	}
}

// TestHandleAccountSONotifyAccessChangedSettlesCreatedEntry lets the cloud list
// decide membership of a created object after an access change.
func TestHandleAccountSONotifyAccessChangedSettlesCreatedEntry(t *testing.T) {
	// Cache an entry this account created.
	acc := NewTestProviderAccount(t, "http://example.invalid")
	meta, err := space.NewSharedObjectMeta("Created Space")
	if err != nil {
		t.Fatalf("build shared object metadata: %v", err)
	}
	acc.soListCtr.SetValue(&sobject.SharedObjectList{})
	acc.cacheSharedObjectListEntry(&sobject.SharedObjectListEntry{
		Ref:    acc.buildSharedObjectRef("so-1"),
		Meta:   meta,
		Source: "created",
	})

	// Revoke access to it.
	acc.handleAccountSONotify(context.Background(), "so-1", &api.SONotifyEventPayload{
		ChangeType: "access_changed",
	})

	// A cloud snapshot without the object now drops it.
	merged := acc.soCreated.merge(&sobject.SharedObjectList{}, acc.soListCtr.GetValue(), 0)
	if n := len(merged.GetSharedObjects()); n != 0 {
		t.Fatalf("expected the created entry to leave with the snapshot, got %d entries", n)
	}
}

// TestMountRetriesOnceConfigMayAdmitSession checks that a mount refused for a
// missing credential tries again when another Session may have enrolled this
// one: on a config notify, also one that arrives during the refused attempt,
// and on a new websocket connection, which may have missed the notify.
func TestMountRetriesOnceConfigMayAdmitSession(t *testing.T) {
	// Track an object whose mounts the test decides. No entity key unlocks.
	acc := NewTestProviderAccount(t, "http://127.0.0.1:0")
	ref, tkr, _ := acc.sobjects.AddKeyRef("so-1")
	defer ref.Release()
	attempts := make(chan chan error)
	done := make(chan error, 1)
	go func() {
		done <- tkr.mountUntilRecovered(t.Context(), func() error {
			result := make(chan error)
			attempts <- result
			return <-result
		})
	}()
	refused := sobject.ErrSharedObjectRecoveryCredentialRequired
	notify := func(change string) {
		acc.handleAccountSONotify(t.Context(), "so-1", &api.SONotifyEventPayload{ChangeType: change})
	}

	// The refusal reaches the waiters, and a config notify starts over.
	(<-attempts) <- refused
	if _, err := tkr.sobjectProm.Await(t.Context()); !errors.Is(err, refused) {
		t.Fatalf("waiter got %v; want the refusal", err)
	}
	notify("configChanged")
	second := <-attempts

	// A notify during the attempt starts another after its refusal.
	notify("configChanged")
	second <- refused
	third := <-attempts

	// So does a new connection, and the admitted mount ends the wait.
	third <- refused
	if _, err := tkr.healthCtr.WaitValueWithValidator(t.Context(), func(h *sobject.SharedObjectHealth) (bool, error) {
		return h.GetStatus() == sobject.SharedObjectHealthStatus_SHARED_OBJECT_HEALTH_STATUS_CLOSED, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	accountWSEvents{acc: acc, ctx: t.Context()}.connected()
	(<-attempts) <- nil
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
