package provider_spacewave_handoff

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestExchangeAuthSessionRejectsOversizedBody verifies HTTP auth-session reads
// enforce maxHandoffResponseBytes instead of reading unbounded response bodies.
func TestExchangeAuthSessionRejectsOversizedBody(t *testing.T) {
	// Serve an oversized response body (>2 MiB) from the mock auth-session endpoint.
	oversized := bytes.Repeat([]byte("X"), 2<<20+32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(oversized)
	}))
	defer srv.Close()

	// Reject the oversized body cleanly.
	if _, err := exchangeAuthSessionResultBody(t.Context(), srv.Client(), srv.URL, "nonce-1"); err == nil {
		t.Fatal("exchangeAuthSessionResultBody accepted oversized HTTP response")
	}
}
