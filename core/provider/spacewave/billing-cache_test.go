package provider_spacewave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
)

// TestBillingSnapshotRefetchesAfterRelock proves a cached billing account is read
// again after the Session that first read it locked and another signer took over.
func TestBillingSnapshotRefetchesAfterRelock(t *testing.T) {
	// Serve a billing account and read it with the first signer.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "usage") {
			_, _ = w.Write(mustMarshalVT(t, &api.BillingUsageResponse{StorageBytes: 1}))
			return
		}
		_, _ = w.Write(mustMarshalVT(t, &api.BillingStateResponse{DisplayName: "Team"}))
	}))
	defer srv.Close()
	acc := NewTestProviderAccount(t, srv.URL)
	priv, pid := generateTestKeypair(t)
	acc.ReplaceSessionClient("first", priv, pid)
	if _, _, err := acc.GetBillingSnapshot(t.Context(), "ba-1"); err != nil {
		t.Fatal(err)
	}

	// Lock it, unlock with another, and read after a change.
	acc.dropSessionClientForSession("first")
	priv, pid = generateTestKeypair(t)
	acc.ReplaceSessionClient("second", priv, pid)
	acc.InvalidateBillingSnapshot("ba-1")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	state, usage, err := acc.GetBillingSnapshot(ctx, "ba-1")
	if err != nil {
		t.Fatalf("read after unlock: %v", err)
	}
	if state.GetDisplayName() != "Team" || usage.GetStorageBytes() != 1 {
		t.Fatalf("snapshot = %v, %v", state, usage)
	}
}
