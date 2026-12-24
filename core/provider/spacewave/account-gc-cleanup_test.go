package provider_spacewave

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	common_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
)

func TestDeleteSharedObjectTriggersGCCleanup(t *testing.T) {
	const soID = "so-cleanup"
	srv := newDeleteSharedObjectTestServer(t, soID)
	defer srv.Close()

	acc := NewTestProviderAccount(t, srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- acc.runGCCleanup(ctx)
	}()

	if err := acc.DeleteSharedObject(context.Background(), soID); err != nil {
		t.Fatalf("delete shared object: %v", err)
	}
	if err := acc.gcCleanupRunner.Wait(context.Background()); err != nil {
		t.Fatalf("wait cleanup: %v", err)
	}
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context canceled, got %v", err)
	}
	if got := acc.gcCleanupRunner.CompletedGeneration(); got != 1 {
		t.Fatalf("expected completed generation 1, got %d", got)
	}
}

// TestDeleteSharedObjectNotFound checks that only the cloud's own answer that it
// lacks the object reads as a deleted one.
func TestDeleteSharedObjectNotFound(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"code":"not_found","message":"Shared object not found"}`, true},
		{"404 page not found", false},
	} {
		// Answer the delete with a 404.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(tc.body))
		}))
		defer srv.Close()

		// Compare what the delete reports.
		err := NewTestProviderAccount(t, srv.URL).DeleteSharedObject(t.Context(), "so-gone")
		if err == nil || errors.Is(err, sobject.ErrSharedObjectNotFound) != tc.want {
			t.Errorf("delete answered with %q = %v", tc.body, err)
		}
	}
}

func TestHandleAccountSONotifyDeleteTriggersGCCleanup(t *testing.T) {
	srv := newSOMetaTestServer(t, http.StatusForbidden, "rbac_denied", nil)
	defer srv.Close()
	acc := NewTestProviderAccount(t, srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- acc.runGCCleanup(ctx)
	}()

	acc.handleAccountSONotify(context.Background(), "so-1", &api.SONotifyEventPayload{
		ChangeType: "delete",
	})
	if err := acc.gcCleanupRunner.Wait(context.Background()); err != nil {
		t.Fatalf("wait cleanup: %v", err)
	}
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context canceled, got %v", err)
	}
	if got := acc.gcCleanupRunner.CompletedGeneration(); got != 1 {
		t.Fatalf("expected completed generation 1, got %d", got)
	}
}

func TestRemoveSharedObjectGCRefsRemovesSpacewaveBucketRoots(t *testing.T) {
	// Hold a root in a shared object's bucket.
	ctx := context.Background()
	vol := newGCCleanupTestVolume(t)
	acc := NewTestProviderAccount(t, "http://example.invalid")
	acc.vol = vol
	soID := "so-1"
	bucketID := BlockStoreBucketID(acc.accountID, SobjectBlockStoreID(soID))
	ref, _, err := vol.PutBlock(ctx, []byte("world"), &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := vol.SetBucketRoots(ctx, bucketID, nil, []block.NamedRoot{{Name: "world", Ref: ref}}); err != nil {
		t.Fatal(err)
	}

	// Deleting the shared object releases the bucket's roots.
	acc.removeSharedObjectGCRefs(ctx, soID, acc.le)
	var roots []block.NamedRoot
	err = vol.ListBucketRoots(ctx, bucketID, "", func(root block.NamedRoot) error {
		roots = append(roots, root)
		return nil
	})
	if err != nil || len(roots) != 0 {
		t.Fatalf("bucket roots after delete = %v err %v, want none", roots, err)
	}
}

func newDeleteSharedObjectTestServer(t *testing.T, soID string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/sobject/"+soID+"/delete" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
}

func newGCCleanupTestVolume(t *testing.T) *common_kvtx.Volume {
	t.Helper()
	kvKey, err := store_kvkey.NewKVKey(store_kvkey.DefaultConfig())
	if err != nil {
		t.Fatalf("new kv key: %v", err)
	}
	vol, err := common_kvtx.NewVolume(
		context.Background(),
		"alpha/gc-cleanup-test",
		kvKey,
		store_kvtx_inmem.NewStore(),
		&store_kvtx.Config{},
		false,
		false,
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("new volume: %v", err)
	}
	t.Cleanup(func() {
		if err := vol.Close(); err != nil {
			t.Fatalf("close volume: %v", err)
		}
	})
	return vol
}
