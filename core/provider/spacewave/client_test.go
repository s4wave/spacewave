package provider_spacewave

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// newTestSignedClient builds a SignedHTTPClient pointed at a test server.
func newTestSignedClient(t *testing.T, baseURL string) (*SignedHTTPClient, peer.ID) {
	t.Helper()
	priv, pid := generateTestKeypair(t)
	cli := &SignedHTTPClient{
		httpCli: http.DefaultClient,
		baseURL: baseURL,
		envPfx:  "spacewave",
		signer:  newSessionSigner("", pid, 0, priv, nil),
	}
	return cli, pid
}

// TestNormalizeSigningEnvPrefix checks the default and explicit signing namespaces.
func TestNormalizeSigningEnvPrefix(t *testing.T) {
	cases := []struct {
		name          string
		signingEnvPfx string
		want          string
	}{
		{
			name:          "empty uses default",
			signingEnvPfx: "",
			want:          "spacewave",
		},
		{
			name:          "explicit staging",
			signingEnvPfx: "spacewave-staging",
			want:          "spacewave-staging",
		},
		{
			name:          "explicit custom",
			signingEnvPfx: "spacewave-dev",
			want:          "spacewave-dev",
		},
	}

	for _, tc := range cases {
		if got := normalizeSigningEnvPrefix(tc.signingEnvPfx); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestClientConstructorsUseExplicitSigningEnvPrefix checks that the entity
// and session clients sign under the namespace they were built with, so a
// staging client's requests verify only as staging requests.
func TestClientConstructorsUseExplicitSigningEnvPrefix(t *testing.T) {
	// Verify each request against a payload in the staging namespace.
	const envPfx = "spacewave-staging"
	priv, pid := generateTestKeypair(t)
	var verified int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var hdrs []string
		for k := range strings.SplitSeq(r.Header.Get("X-Signed-Headers"), ",") {
			if k != "" {
				hdrs = append(hdrs, k+"="+r.Header.Get(k))
			}
		}
		ts, _ := strconv.ParseInt(r.Header.Get("X-Timestamp"), 10, 64)
		payload, err := (&api.SigningPayload{
			EnvPrefix:     envPfx,
			Method:        r.Method,
			Path:          r.URL.Path,
			TimestampMs:   ts,
			BodyHashHex:   r.Header.Get("X-Sw-Hash"),
			SignedHeaders: strings.Join(hdrs, ","),
		}).MarshalVT()
		sig, serr := base64.StdEncoding.DecodeString(r.Header.Get("X-Signature"))
		if err != nil || serr != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if ok, err := priv.GetPublic().Verify(payload, sig); err != nil || !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		verified++
	}))
	defer srv.Close()

	// Send one request through each constructor's client.
	entityCli := NewEntityClientDirect(http.DefaultClient, srv.URL, envPfx, priv, pid)
	sessCli := NewSessionClient(http.DefaultClient, srv.URL, envPfx, priv, pid.String())
	for name, cli := range map[string]*SignedHTTPClient{
		"entity":  entityCli.SignedHTTPClient,
		"session": sessCli.SignedHTTPClient,
	} {
		if _, err := cli.doGet(t.Context(), "/api/test", SeedReasonColdSeed); err != nil {
			t.Fatalf("%s client request did not verify in %s: %v", name, envPfx, err)
		}
	}
	if verified != 2 {
		t.Fatalf("verified %d requests, want 2", verified)
	}
}

// TestSignRequest_Headers verifies signRequest sets all expected auth headers.
func TestSignRequest_Headers(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	cli := &SignedHTTPClient{
		httpCli: http.DefaultClient,
		baseURL: "http://localhost",
		envPfx:  "spacewave",
		signer:  newSessionSigner("", pid, 0, priv, nil),
	}

	// Build the request whose signed headers the test checks.
	req, err := http.NewRequest(http.MethodPost, "http://localhost/test", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Sign the request with a known body.
	body := []byte("hello")
	if err := cli.signRequest(req, body); err != nil {
		t.Fatalf("signRequest: %v", err)
	}

	// Verify required headers are set.
	if req.Header.Get("X-Peer-ID") == "" {
		t.Fatal("missing X-Peer-ID header")
	}
	if req.Header.Get("X-Peer-ID") != pid.String() {
		t.Fatalf("X-Peer-ID mismatch: got %q, want %q", req.Header.Get("X-Peer-ID"), pid.String())
	}

	// Require the signature timestamp header to contain a valid time.
	ts := req.Header.Get("X-Timestamp")
	if ts == "" {
		t.Fatal("missing X-Timestamp header")
	}
	if _, err := strconv.ParseInt(ts, 10, 64); err != nil {
		t.Fatalf("X-Timestamp not a valid int: %v", err)
	}

	// Check the body digest included in the authentication headers.
	bodyHash := req.Header.Get("X-Sw-Hash")
	if bodyHash == "" {
		t.Fatal("missing X-Sw-Hash header")
	}
	expectedHash := sha256.Sum256(body)
	if bodyHash != hex.EncodeToString(expectedHash[:]) {
		t.Fatalf("X-Sw-Hash mismatch: got %q, want %q", bodyHash, hex.EncodeToString(expectedHash[:]))
	}

	// Require the encoded request signature header.
	sig := req.Header.Get("X-Signature")
	if sig == "" {
		t.Fatal("missing X-Signature header")
	}
	if _, err := base64.StdEncoding.DecodeString(sig); err != nil {
		t.Fatalf("X-Signature not valid base64: %v", err)
	}
}

// TestSignRequest_SignedHeaders verifies X-Signed-Headers is set when signable
// headers are present.
func TestSignRequest_SignedHeaders(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	cli := &SignedHTTPClient{
		httpCli: http.DefaultClient,
		baseURL: "http://localhost",
		envPfx:  "spacewave",
		signer:  newSessionSigner("", pid, 0, priv, nil),
	}

	// Build the request whose signed headers the test checks.
	req, err := http.NewRequest(http.MethodPost, "http://localhost/test", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Pack-ID", "pack123")

	// Sign the prepared request through the client signer.
	if err := cli.signRequest(req, []byte("{}")); err != nil {
		t.Fatalf("signRequest: %v", err)
	}

	// Check the canonical list of headers covered by the signature.
	sh := req.Header.Get("X-Signed-Headers")
	if sh == "" {
		t.Fatal("expected X-Signed-Headers to be set")
	}
	// The signed headers should be sorted and include content-type and x-pack-id.
	parts := strings.Split(sh, ",")
	found := map[string]bool{}
	for _, p := range parts {
		found[p] = true
	}
	if !found["content-type"] {
		t.Fatal("X-Signed-Headers missing content-type")
	}
	if !found["x-pack-id"] {
		t.Fatal("X-Signed-Headers missing x-pack-id")
	}
}

// TestSignRequest_NoSignedHeadersWhenAbsent verifies X-Signed-Headers is not
// set when no signable headers are present on the request.
func TestSignRequest_NoSignedHeadersWhenAbsent(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	cli := &SignedHTTPClient{
		httpCli: http.DefaultClient,
		baseURL: "http://localhost",
		envPfx:  "spacewave",
		signer:  newSessionSigner("", pid, 0, priv, nil),
	}

	// Build the request whose signed headers the test checks.
	req, err := http.NewRequest(http.MethodGet, "http://localhost/test", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Sign the prepared request through the client signer.
	if err := cli.signRequest(req, nil); err != nil {
		t.Fatalf("signRequest: %v", err)
	}

	// Require the signing header list to be absent when no headers were signed.
	if req.Header.Get("X-Signed-Headers") != "" {
		t.Fatal("X-Signed-Headers should not be set for request without signable headers")
	}
}

// TestSignRequest_NoPrivateKey verifies signRequest returns an error without a
// key.
func TestSignRequest_NoPrivateKey(t *testing.T) {
	cli := &SignedHTTPClient{
		httpCli: http.DefaultClient,
		baseURL: "http://localhost",
		envPfx:  "spacewave",
	}

	req, err := http.NewRequest(http.MethodGet, "http://localhost/test", nil)
	if err != nil {
		t.Fatal(err)
	}

	err = cli.signRequest(req, nil)
	if err == nil {
		t.Fatal("expected error when no private key configured")
	}
}

// TestSignRequest_SignatureVerifies verifies the signature can be verified with
// the public key.
func TestSignRequest_SignatureVerifies(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	cli := &SignedHTTPClient{
		httpCli: http.DefaultClient,
		baseURL: "http://localhost",
		envPfx:  "spacewave",
		signer:  newSessionSigner("", pid, 0, priv, nil),
	}

	// Sign the request with a known body.
	body := []byte("test-body")
	req, err := http.NewRequest(http.MethodPost, "http://localhost/api/test", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")

	// Sign the prepared request through the client signer.
	if err := cli.signRequest(req, body); err != nil {
		t.Fatalf("signRequest: %v", err)
	}

	// Reconstruct the payload that was signed using proto binary serialization.
	ts := req.Header.Get("X-Timestamp")
	timestampMs, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		t.Fatalf("parsing timestamp: %v", err)
	}
	bodyHashHex := req.Header.Get("X-Sw-Hash")
	signedHdrs := req.Header.Get("X-Signed-Headers")
	var hdrs strings.Builder
	if signedHdrs != "" {
		keys := strings.Split(signedHdrs, ",")
		for i, k := range keys {
			if i > 0 {
				hdrs.WriteByte(',')
			}
			hdrs.WriteString(k)
			hdrs.WriteByte('=')
			hdrs.WriteString(req.Header.Get(k))
		}
	}

	// Reconstruct the binary signing payload for signature verification.
	payload := &api.SigningPayload{
		EnvPrefix:     "spacewave",
		Method:        "POST",
		Path:          "/api/test",
		TimestampMs:   timestampMs,
		ContentLength: int64(len(body)),
		BodyHashHex:   bodyHashHex,
		SignedHeaders: hdrs.String(),
	}
	payloadBytes, err := payload.MarshalVT()
	if err != nil {
		t.Fatalf("marshal signing payload: %v", err)
	}

	// Decode the signature the client placed in the request.
	sigB64 := req.Header.Get("X-Signature")
	sigBytes, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		t.Fatalf("decoding signature: %v", err)
	}

	// Verify the signature against the session public key.
	pub := priv.GetPublic()
	ok, err := pub.Verify(payloadBytes, sigBytes)
	if err != nil {
		t.Fatalf("verifying signature: %v", err)
	}
	if !ok {
		t.Fatal("signature verification failed")
	}
}

// TestDoResendsRateLimitedRequest checks that a rate_limited response is
// resent with the same body after the delay the Cloud specifies.
func TestDoResendsRateLimitedRequest(t *testing.T) {
	// Encode the Cloud's rate limit response.
	errResp := &api.ErrorResponse{
		Code:              "rate_limited",
		Message:           "retry later",
		Retryable:         true,
		RetryAfterSeconds: 1,
	}
	errData, err := errResp.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}

	// Limit the first request and echo the body of the next.
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write(errData)
			return
		}
		_, _ = io.Copy(w, r.Body)
	}))
	defer srv.Close()

	// Post once and expect the resent body back.
	cli, _ := newTestSignedClient(t, srv.URL)
	resp, err := cli.doPost(context.Background(), "/test", "text/plain", []byte("hello"), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if string(resp) != "hello" || requests != 2 {
		t.Fatalf("got body %q after %d requests, want hello after 2", resp, requests)
	}
}

// TestDoPost_Success verifies doPost sends a signed POST and returns the body.
func TestDoPost_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.Header.Get("X-Peer-ID") == "" {
			t.Error("missing X-Peer-ID")
		}
		if r.Header.Get("X-Signature") == "" {
			t.Error("missing X-Signature")
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != "request-body" {
			t.Errorf("unexpected body: %q", body)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("response-ok"))
	}))
	defer srv.Close()

	cli, _ := newTestSignedClient(t, srv.URL)
	resp, err := cli.doPost(context.Background(), "/test", "text/plain", []byte("request-body"), nil, SeedReasonMutation)
	if err != nil {
		t.Fatalf("doPost: %v", err)
	}
	if string(resp) != "response-ok" {
		t.Fatalf("unexpected response: %q", resp)
	}
}

// TestDoPost_ExtraHeaders verifies doPost sends extra headers on the request.
func TestDoPost_ExtraHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Custom") != "val" {
			t.Errorf("missing custom header, got %q", r.Header.Get("X-Custom"))
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cli, _ := newTestSignedClient(t, srv.URL)
	_, err := cli.doPost(context.Background(), "/test", "text/plain", nil, map[string]string{
		"X-Custom": "val",
	}, SeedReasonMutation)
	if err != nil {
		t.Fatalf("doPost: %v", err)
	}
}

// TestDoPost_ErrorStatus verifies doPost returns an error for non-2xx status
// codes.
func TestDoPost_ErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("forbidden"))
	}))
	defer srv.Close()

	cli, _ := newTestSignedClient(t, srv.URL)
	_, err := cli.doPost(context.Background(), "/test", "text/plain", nil, nil, SeedReasonMutation)
	if err == nil {
		t.Fatal("expected error for 403 status")
	}
	if !strings.Contains(err.Error(), "403") {
		t.Fatalf("error should contain status code 403: %v", err)
	}
}

// TestDoGet_Success verifies doGet sends a signed GET and returns the body.
func TestDoGet_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		if r.Header.Get("X-Peer-ID") == "" {
			t.Error("missing X-Peer-ID")
		}
		if r.Header.Get("X-Signature") == "" {
			t.Error("missing X-Signature")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("get-response"))
	}))
	defer srv.Close()

	cli, _ := newTestSignedClient(t, srv.URL)
	resp, err := cli.doGet(context.Background(), "/data", SeedReasonColdSeed)
	if err != nil {
		t.Fatalf("doGet: %v", err)
	}
	if string(resp) != "get-response" {
		t.Fatalf("unexpected response: %q", resp)
	}
}

// TestGetAdminJSONKeepsPathBelowAdmin verifies GetAdminJSON sends the query
// unchanged and rejects paths that leave /api/admin.
func TestGetAdminJSONKeepsPathBelowAdmin(t *testing.T) {
	// Serve an echo of each request URI the client sends.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.URL.RequestURI()))
	}))
	defer srv.Close()

	// Read one admin route with a query that must reach the server unchanged.
	signed, _ := newTestSignedClient(t, srv.URL)
	cli := &SessionClient{SignedHTTPClient: signed}
	resp, err := cli.GetAdminJSON(context.Background(), "accounts?q=a/../b&limit=5")
	if err != nil {
		t.Fatalf("GetAdminJSON: %v", err)
	}
	if got, want := string(resp), "/api/admin/accounts?q=a/../b&limit=5"; got != want {
		t.Fatalf("request URI: got %q, want %q", got, want)
	}

	// Reject paths that escape the admin routes or reference another host.
	for _, requestPath := range []string{"../session", "accounts/../../x", "%2e%2e/x", "//evil.example/api/admin", "https://evil.example/"} {
		if _, err := cli.GetAdminJSON(context.Background(), requestPath); err == nil {
			t.Fatalf("GetAdminJSON(%q): expected error", requestPath)
		}
	}
}

// TestDoGet_ErrorStatus verifies doGet returns an error for non-200 status.
func TestDoGet_ErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("not found"))
	}))
	defer srv.Close()

	cli, _ := newTestSignedClient(t, srv.URL)
	_, err := cli.doGet(context.Background(), "/missing", SeedReasonColdSeed)
	if err == nil {
		t.Fatal("expected error for 404 status")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Fatalf("error should contain status code 404: %v", err)
	}
}

// TestUpdateSOMetadata_Success verifies UpdateSOMetadata posts the expected
// payload.
func TestUpdateSOMetadata_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if got := r.URL.Path; got != "/api/sobject/so-123/update" {
			t.Errorf("unexpected path: %s", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/octet-stream" {
			t.Errorf("unexpected content type: %s", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		var req api.SpaceMetadataResponse
		if err := req.UnmarshalVT(body); err != nil {
			t.Fatalf("unmarshal request: %v", err)
		}
		if req.GetDisplayName() != "Renamed Space" {
			t.Fatalf("unexpected display name: %q", req.GetDisplayName())
		}

		resp := &api.SpaceMetadataResponse{
			DisplayName: "Renamed Space",
			ObjectType:  "space",
		}
		data, err := resp.MarshalVT()
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	signedCli, _ := newTestSignedClient(t, srv.URL)
	cli := &SessionClient{SignedHTTPClient: signedCli}
	data, err := cli.UpdateSOMetadata(context.Background(), "so-123", &api.SpaceMetadataResponse{DisplayName: "Renamed Space"})
	if err != nil {
		t.Fatalf("UpdateSOMetadata: %v", err)
	}

	var resp api.SpaceMetadataResponse
	if err := resp.UnmarshalVT(data); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.GetDisplayName() != "Renamed Space" {
		t.Fatalf("unexpected response display name: %q", resp.GetDisplayName())
	}
	if resp.GetObjectType() != "space" {
		t.Fatalf("unexpected response object type: %q", resp.GetObjectType())
	}
}

// TestSessionClientUsernameTargetedInviteRequests checks username and invitation request encoding.
func TestSessionClientUsernameTargetedInviteRequests(t *testing.T) {
	priv, pid := generateTestKeypair(t)

	t.Run("resolve", func(t *testing.T) {
		// Serve the resolve route, checking the request it receives.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Check the method, path and content type.
			if r.Method != http.MethodPost {
				t.Errorf("expected POST, got %s", r.Method)
			}
			if r.URL.Path != "/api/account/username/resolve" {
				t.Errorf("unexpected path: %s", r.URL.Path)
			}
			if got := r.Header.Get("Content-Type"); got != "application/octet-stream" {
				t.Errorf("unexpected content type: %s", got)
			}

			// Decode the request and check its fields.
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("read request body: %v", err)
			}
			var req api.ResolveUsernameRequest
			if err := req.UnmarshalVT(body); err != nil {
				t.Fatalf("unmarshal request: %v", err)
			}
			if req.GetUsername() != "carol" {
				t.Fatalf("unexpected username: %q", req.GetUsername())
			}
			if req.GetPurpose() != api.TargetedInvitePurpose_TARGETED_INVITE_PURPOSE_ORGANIZATION {
				t.Fatalf("unexpected purpose: %v", req.GetPurpose())
			}
			if req.GetOrgId() != "org-001" {
				t.Fatalf("unexpected org id: %q", req.GetOrgId())
			}

			// Answer with a resolved account.
			resp := &api.ResolveUsernameResponse{
				Found:        true,
				AccountId:    "acct-target",
				EntityId:     "carol",
				DomainId:     "test.spacewave.app",
				Relationship: "org_member",
				CanInvite:    true,
			}
			data, err := resp.MarshalVT()
			if err != nil {
				t.Fatalf("marshal response: %v", err)
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		}))
		defer srv.Close()

		// Resolve the username and check the answer.
		cli := NewSessionClient(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid.String())
		resp, err := cli.ResolveUsername(context.Background(), &api.ResolveUsernameRequest{
			Username: "carol",
			Purpose:  api.TargetedInvitePurpose_TARGETED_INVITE_PURPOSE_ORGANIZATION,
			OrgId:    "org-001",
		})
		if err != nil {
			t.Fatalf("ResolveUsername: %v", err)
		}
		if !resp.GetFound() || resp.GetAccountId() != "acct-target" || !resp.GetCanInvite() {
			t.Fatalf("unexpected response: %#v", resp)
		}
	})
}

// TestTargetedInvitationEnvelopeSignatureVerification checks signer identity and payload integrity.
func TestTargetedInvitationEnvelopeSignatureVerification(t *testing.T) {
	// Sign an invitation with the session identity.
	priv, pid := generateTestKeypair(t)
	cli := NewSessionClient(http.DefaultClient, "http://localhost", DefaultSigningEnvPrefix, priv, pid.String())
	envelope := &api.TargetedInvitationEnvelope{
		SchemaVersion:      1,
		Purpose:            api.TargetedInvitePurpose_TARGETED_INVITE_PURPOSE_SPACE,
		ContextId:          "space-001",
		ActorAccountId:     "acct-actor",
		ActorEntityUuid:    "actor-uuid",
		ActorAccountEpoch:  2,
		SignerPeerId:       pid.String(),
		TargetAccountId:    "acct-target",
		TargetEntityId:     "alice",
		TargetEntityUuid:   "target-uuid",
		TargetAccountEpoch: 3,
		Role:               "reader",
		ExpiresAt:          987654321,
		Nonce:              []byte("nonce-1234567890"),
		Payload:            []byte("payload"),
	}
	if err := cli.SignTargetedInvitationEnvelope(envelope); err != nil {
		t.Fatalf("SignTargetedInvitationEnvelope: %v", err)
	}
	if err := VerifyTargetedInvitationEnvelope(envelope); err != nil {
		t.Fatalf("VerifyTargetedInvitationEnvelope: %v", err)
	}

	// Reject a payload changed after signing.
	tampered := envelope.CloneVT()
	tampered.Payload = []byte("other-payload")
	if err := VerifyTargetedInvitationEnvelope(tampered); err == nil {
		t.Fatalf("expected tampered envelope verification to fail")
	}

	// Preserve the peer parsing stage for malformed and non-embedded signer keys.
	for _, tc := range []struct {
		peerID string
		prefix string
	}{
		{peerID: "invalid-peer", prefix: "decode peer ID: failed to parse peer ID: "},
		{peerID: peer.ID("\x12\x20" + strings.Repeat("\x00", 32)).String(), prefix: "extract public key: public key is not embedded in peer ID"},
	} {
		t.Run(tc.prefix, func(t *testing.T) {
			invalid := envelope.CloneVT()
			invalid.SignerPeerId = tc.peerID
			if err := VerifyTargetedInvitationEnvelope(invalid); err == nil || !strings.HasPrefix(err.Error(), tc.prefix) {
				t.Fatalf("signer error = %v, want prefix %q", err, tc.prefix)
			}
		})
	}

}

// TestRegisterAccount_Success verifies RegisterAccount sends the correct proto
// binary and parses the response.
func TestRegisterAccount_Success(t *testing.T) {
	priv, pid := generateTestKeypair(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/account/register") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("unexpected content type: %s", r.Header.Get("Content-Type"))
		}

		// Decode the request body.
		body, _ := io.ReadAll(r.Body)
		reqMsg := &api.RegisterAccountRequest{}
		if err := reqMsg.UnmarshalVT(body); err != nil {
			t.Fatalf("unmarshal request: %v", err)
		}
		if reqMsg.GetEntityId() != "test-entity" {
			t.Errorf("unexpected entity_id: %s", reqMsg.GetEntityId())
		}
		if len(reqMsg.GetKeypairs()) != 1 {
			t.Fatalf("expected 1 keypair, got %d", len(reqMsg.GetKeypairs()))
		}
		kp := reqMsg.GetKeypairs()[0]
		if kp.GetPeerId() != pid.String() {
			t.Errorf("keypair peer_id mismatch: %s", kp.GetPeerId())
		}
		if kp.GetAuthMethod() != "ed25519" {
			t.Errorf("unexpected auth_method: %s", kp.GetAuthMethod())
		}

		// Return a response.
		resp := &api.RegisterAccountResponse{AccountId: "acct-123"}
		data, _ := resp.MarshalVT()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	cli := NewEntityClientDirect(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid)
	accountID, err := cli.RegisterAccount(context.Background(), "test-entity", "ed25519", nil, "")
	if err != nil {
		t.Fatalf("RegisterAccount: %v", err)
	}
	if accountID != "acct-123" {
		t.Fatalf("unexpected account ID: %q", accountID)
	}
}

// TestRegisterAccount_MissingAccountID verifies RegisterAccount returns an
// error when the response has no account_id.
func TestRegisterAccount_MissingAccountID(t *testing.T) {
	priv, pid := generateTestKeypair(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := &api.RegisterAccountResponse{}
		data, _ := resp.MarshalVT()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	cli := NewEntityClientDirect(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid)
	_, err := cli.RegisterAccount(context.Background(), "test-entity", "ed25519", nil, "")
	if err == nil {
		t.Fatal("expected error for missing account_id")
	}
	if !strings.Contains(err.Error(), "missing account_id") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestRegisterAccount_NoPrivateKey verifies RegisterAccount returns an error
// without a key.
func TestRegisterAccount_NoPrivateKey(t *testing.T) {
	_, pid := generateTestKeypair(t)
	cli := &EntityClient{
		SignedHTTPClient: &SignedHTTPClient{
			httpCli: http.DefaultClient,
			baseURL: "http://localhost",
			envPfx:  "spacewave",
			signer:  newSessionSigner("", pid, 0, nil, nil),
		},
	}

	// Require account registration to reject a missing private key.
	_, err := cli.RegisterAccount(context.Background(), "test", "ed25519", nil, "")
	if err == nil {
		t.Fatal("expected error for missing private key")
	}
}

// TestRegisterSessionDirect_Success verifies RegisterSessionDirect sends the
// correct request.
func TestRegisterSessionDirect_Success(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	_, sessionPID := generateTestKeypair(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/account/session/register") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}

		body, _ := io.ReadAll(r.Body)
		reqMsg := &api.RegisterSessionRequest{}
		if err := reqMsg.UnmarshalVT(body); err != nil {
			t.Fatalf("unmarshal request: %v", err)
		}
		if reqMsg.GetSessionPeerId() != sessionPID.String() {
			t.Errorf("unexpected session_peer_id: %s", reqMsg.GetSessionPeerId())
		}
		if reqMsg.GetDeviceInfo() != "test-device" {
			t.Errorf("unexpected device_info: %s", reqMsg.GetDeviceInfo())
		}

		resp := &api.RegisterSessionResponse{
			PeerId:    sessionPID.String(),
			AccountId: "acct-789",
		}
		data, _ := resp.MarshalVT()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	cli := NewEntityClientDirect(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid)
	err := cli.RegisterSessionDirect(context.Background(), sessionPID.String(), "test-device")
	if err != nil {
		t.Fatalf("RegisterSessionDirect: %v", err)
	}
}

// TestRegisterSessionWithRequest_SendsRequestShape checks the session registration request fields.
func TestRegisterSessionWithRequest_SendsRequestShape(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	_, sessionPID := generateTestKeypair(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/api/account/session/register" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("X-Turnstile-Token"); got != "turnstile-token" {
			t.Errorf("unexpected turnstile token header: %s", got)
		}
		if got := r.Header.Get("X-Device-Type"); got != deviceTypeValue {
			t.Errorf("unexpected device type header: %s", got)
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		reqMsg := &api.RegisterSessionRequest{}
		if err := reqMsg.UnmarshalVT(body); err != nil {
			t.Fatalf("unmarshal request: %v", err)
		}
		if reqMsg.GetSessionPeerId() != sessionPID.String() {
			t.Errorf("unexpected session_peer_id: %s", reqMsg.GetSessionPeerId())
		}
		if reqMsg.GetDeviceInfo() != "device-info" {
			t.Errorf("unexpected device_info: %s", reqMsg.GetDeviceInfo())
		}
		if reqMsg.GetEntityId() != "entity-id" {
			t.Errorf("unexpected entity_id: %s", reqMsg.GetEntityId())
		}
		if reqMsg.GetType() != session.SessionType_SESSION_TYPE_DEVICE {
			t.Errorf("unexpected type: %v", reqMsg.GetType())
		}
		if reqMsg.GetLabel() != "Lab Mac mini" {
			t.Errorf("unexpected label: %s", reqMsg.GetLabel())
		}

		resp := &api.RegisterSessionResponse{
			PeerId:    sessionPID.String(),
			AccountId: "acct-789",
			EntityId:  "entity-id",
			Created:   true,
		}
		data, err := resp.MarshalVT()
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	cli := NewEntityClientDirect(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid)
	resp, err := cli.RegisterSessionWithRequest(context.Background(), &api.RegisterSessionRequest{
		SessionPeerId: sessionPID.String(),
		DeviceInfo:    "device-info",
		EntityId:      "entity-id",
		Type:          session.SessionType_SESSION_TYPE_DEVICE,
		Label:         "Lab Mac mini",
	}, "turnstile-token")
	if err != nil {
		t.Fatalf("RegisterSessionWithRequest: %v", err)
	}
	if !resp.GetCreated() {
		t.Fatalf("expected created=true")
	}
	if resp.GetAccountId() != "acct-789" {
		t.Fatalf("unexpected account_id: %s", resp.GetAccountId())
	}
}

// TestRollbackSessionRegistration_Success checks rollback request encoding.
func TestRollbackSessionRegistration_Success(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	_, sessionPID := generateTestKeypair(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		expectedPath := "/api/account/session/" + sessionPID.String() + "/registration"
		if r.URL.Path != expectedPath {
			t.Errorf("unexpected path: got %s, want %s", r.URL.Path, expectedPath)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	cli := NewEntityClientDirect(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid)
	if err := cli.RollbackSessionRegistration(context.Background(), sessionPID.String()); err != nil {
		t.Fatalf("RollbackSessionRegistration: %v", err)
	}
}

// TestSignMultiSig_Success verifies signMultiSig produces valid signatures.
func TestSignMultiSig_Success(t *testing.T) {
	priv1, pid1 := generateTestKeypair(t)
	priv2, pid2 := generateTestKeypair(t)

	cli := NewEntityClientDirect(http.DefaultClient, "http://localhost", DefaultSigningEnvPrefix, priv1, pid1)

	envelope := []byte("test-envelope-bytes")
	keys := []crypto.PrivKey{priv1, priv2}
	peerIDs := []string{pid1.String(), pid2.String()}

	sigs, err := cli.signMultiSig(envelope, keys, peerIDs)
	if err != nil {
		t.Fatalf("signMultiSig: %v", err)
	}

	if len(sigs) != 2 {
		t.Fatalf("expected 2 signatures, got %d", len(sigs))
	}

	// All signatures share the same timestamp.
	signedAt := sigs[0].GetSignedAt()
	payload := BuildMultiSigPayload(signedAt, envelope)

	// Verify each signature against the full signing payload.
	for i, sig := range sigs {
		if sig.GetPeerId() != peerIDs[i] {
			t.Errorf("sig[%d] peer_id: got %q, want %q", i, sig.GetPeerId(), peerIDs[i])
		}
		if sig.GetSignedAt() == nil {
			t.Fatalf("sig[%d] signed_at is nil", i)
		}
		pub := keys[i].GetPublic()
		ok, err := pub.Verify(payload, sig.GetSignature())
		if err != nil {
			t.Fatalf("verify sig[%d]: %v", i, err)
		}
		if !ok {
			t.Fatalf("sig[%d] verification failed", i)
		}
	}
}

// TestSignMultiSig_LengthMismatch verifies signMultiSig rejects mismatched
// key/peerID lengths.
func TestSignMultiSig_LengthMismatch(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	cli := NewEntityClientDirect(http.DefaultClient, "http://localhost", DefaultSigningEnvPrefix, priv, pid)

	_, err := cli.signMultiSig([]byte("envelope"), []crypto.PrivKey{priv}, []string{})
	if err == nil {
		t.Fatal("expected error for length mismatch")
	}
}

// TestAddKeypair_Success verifies AddKeypair sends a multi-sig request.
func TestAddKeypair_Success(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	_, newPID := generateTestKeypair(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		expectedPath := "/api/account/acct-123/keypair/add"
		if r.URL.Path != expectedPath {
			t.Errorf("unexpected path: got %s, want %s", r.URL.Path, expectedPath)
		}
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("unexpected content type: %s", r.Header.Get("Content-Type"))
		}

		body, _ := io.ReadAll(r.Body)
		req := &api.MultiSigRequest{}
		if err := req.UnmarshalVT(body); err != nil {
			t.Fatalf("unmarshal multi-sig request: %v", err)
		}
		if len(req.GetEnvelope()) == 0 {
			t.Fatal("envelope is empty")
		}
		if len(req.GetSignatures()) != 1 {
			t.Fatalf("expected 1 signature, got %d", len(req.GetSignatures()))
		}
		if req.GetSignatures()[0].GetPeerId() != pid.String() {
			t.Errorf("unexpected signer peer_id: %s", req.GetSignatures()[0].GetPeerId())
		}

		// Decode the typed envelope and verify its bindings.
		env := &api.MultiSigActionEnvelope{}
		if err := env.UnmarshalVT(req.GetEnvelope()); err != nil {
			t.Fatalf("unmarshal envelope: %v", err)
		}
		if env.GetAccountId() != "acct-123" {
			t.Errorf("unexpected envelope account_id: %s", env.GetAccountId())
		}
		if env.GetKind() != api.MultiSigActionKind_MULTI_SIG_ACTION_KIND_ADD_KEYPAIR {
			t.Errorf("unexpected envelope kind: %v", env.GetKind())
		}
		if env.GetMethod() != http.MethodPost {
			t.Errorf("unexpected envelope method: %s", env.GetMethod())
		}
		if env.GetPath() != expectedPath {
			t.Errorf("unexpected envelope path: %s", env.GetPath())
		}

		// Verify the payload is a valid AddKeypairAction.
		action := &api.AddKeypairAction{}
		if err := action.UnmarshalVT(env.GetPayload()); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if action.GetKeypair().GetPeerId() != newPID.String() {
			t.Errorf("unexpected keypair peer_id: %s", action.GetKeypair().GetPeerId())
		}

		// Verify signature over the envelope bytes.
		pub := priv.GetPublic()
		payload := BuildMultiSigPayload(req.GetSignatures()[0].GetSignedAt(), req.GetEnvelope())
		ok, err := pub.Verify(payload, req.GetSignatures()[0].GetSignature())
		if err != nil {
			t.Fatalf("verify signature: %v", err)
		}
		if !ok {
			t.Fatal("signature verification failed")
		}

		respBody, err := (&api.MultiSigActionResponse{
			Result: &api.MultiSigActionResponse_KeypairAdd{
				KeypairAdd: &api.KeypairAddResult{KeypairId: newPID.String()},
			},
		}).MarshalVT()
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(respBody)
	}))
	defer srv.Close()

	cli := NewEntityClientDirect(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid)

	keypair := &session.EntityKeypair{
		PeerId:     newPID.String(),
		AuthMethod: "pem",
	}

	result, err := cli.AddKeypair(context.Background(), "acct-123", keypair, []crypto.PrivKey{priv}, []string{pid.String()})
	if err != nil {
		t.Fatalf("AddKeypair: %v", err)
	}
	if result.GetKeypairId() != newPID.String() {
		t.Fatalf("unexpected keypair_id: got %q want %q", result.GetKeypairId(), newPID.String())
	}
}

// TestRemoveKeypair_Success verifies RemoveKeypair sends a multi-sig request.
func TestRemoveKeypair_Success(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	_, removePID := generateTestKeypair(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		expectedPath := "/api/account/acct-456/keypair/remove"
		if r.URL.Path != expectedPath {
			t.Errorf("unexpected path: got %s, want %s", r.URL.Path, expectedPath)
		}

		body, _ := io.ReadAll(r.Body)
		req := &api.MultiSigRequest{}
		if err := req.UnmarshalVT(body); err != nil {
			t.Fatalf("unmarshal multi-sig request: %v", err)
		}

		env := &api.MultiSigActionEnvelope{}
		if err := env.UnmarshalVT(req.GetEnvelope()); err != nil {
			t.Fatalf("unmarshal envelope: %v", err)
		}
		if env.GetKind() != api.MultiSigActionKind_MULTI_SIG_ACTION_KIND_REMOVE_KEYPAIR {
			t.Errorf("unexpected envelope kind: %v", env.GetKind())
		}
		if env.GetPath() != expectedPath {
			t.Errorf("unexpected envelope path: %s", env.GetPath())
		}

		action := &api.RemoveKeypairAction{}
		if err := action.UnmarshalVT(env.GetPayload()); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if action.GetPeerId() != removePID.String() {
			t.Errorf("unexpected peer_id to remove: %s", action.GetPeerId())
		}

		respBody, err := (&api.MultiSigActionResponse{
			Result: &api.MultiSigActionResponse_KeypairRemove{
				KeypairRemove: &api.KeypairRemoveResult{Removed: true},
			},
		}).MarshalVT()
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(respBody)
	}))
	defer srv.Close()

	cli := NewEntityClientDirect(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid)
	result, err := cli.RemoveKeypair(context.Background(), "acct-456", removePID.String(), []crypto.PrivKey{priv}, []string{pid.String()})
	if err != nil {
		t.Fatalf("RemoveKeypair: %v", err)
	}
	if !result.GetRemoved() {
		t.Fatalf("expected removed=true, got %v", result.GetRemoved())
	}
}

// TestRevokeSession_Success verifies RevokeSession uses the threshold-aware
// account multi-sig route, not the removed legacy entity-signed revoke route.
func TestRevokeSession_Success(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	sessionPeerID := "12D3KooWSessionPeer1"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		expectedPath := "/api/account/acct-789/session/" + sessionPeerID
		if r.URL.Path != expectedPath {
			t.Errorf("unexpected path: got %s, want %s", r.URL.Path, expectedPath)
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		req := &api.MultiSigRequest{}
		if err := req.UnmarshalVT(body); err != nil {
			t.Fatalf("unmarshal multi-sig request: %v", err)
		}

		env := &api.MultiSigActionEnvelope{}
		if err := env.UnmarshalVT(req.GetEnvelope()); err != nil {
			t.Fatalf("unmarshal envelope: %v", err)
		}
		if env.GetAccountId() != "acct-789" {
			t.Errorf("unexpected envelope account_id: %s", env.GetAccountId())
		}
		if env.GetKind() != api.MultiSigActionKind_MULTI_SIG_ACTION_KIND_REVOKE_SESSION {
			t.Errorf("unexpected envelope kind: %v", env.GetKind())
		}
		if env.GetMethod() != http.MethodDelete {
			t.Errorf("unexpected envelope method: %s", env.GetMethod())
		}
		if env.GetPath() != expectedPath {
			t.Errorf("unexpected envelope path: %s", env.GetPath())
		}

		action := &api.RevokeSessionAction{}
		if err := action.UnmarshalVT(env.GetPayload()); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if action.GetSessionPeerId() != sessionPeerID {
			t.Errorf("unexpected session peer_id: %s", action.GetSessionPeerId())
		}

		respBody, err := (&api.MultiSigActionResponse{
			Result: &api.MultiSigActionResponse_SessionRevoke{
				SessionRevoke: &api.SessionRevokeResult{Revoked: true},
			},
		}).MarshalVT()
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(respBody)
	}))
	defer srv.Close()

	cli := NewEntityClientDirect(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid)
	result, err := cli.RevokeSession(
		context.Background(),
		"acct-789",
		sessionPeerID,
		[]crypto.PrivKey{priv},
		[]string{pid.String()},
	)
	if err != nil {
		t.Fatalf("RevokeSession: %v", err)
	}
	if !result.GetRevoked() {
		t.Fatalf("expected revoked=true, got %v", result.GetRevoked())
	}
}

// TestEnsureAccountSObjectBinding_Success checks the account object binding request.
func TestEnsureAccountSObjectBinding_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/api/account/sobject-binding/ensure" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("unexpected content type: %s", r.Header.Get("Content-Type"))
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		req := &api.EnsureAccountSObjectBindingRequest{}
		if err := req.UnmarshalVT(body); err != nil {
			t.Fatalf("unmarshal ensure binding request: %v", err)
		}
		if req.GetPurpose() != "account-settings" {
			t.Fatalf("unexpected binding purpose: %q", req.GetPurpose())
		}

		respBody, err := (&api.EnsureAccountSObjectBindingResponse{
			Binding: &api.AccountSObjectBinding{
				Purpose: "account-settings",
				SoId:    "so-123",
				State:   api.AccountSObjectBindingState_ACCOUNT_SOBJECT_BINDING_STATE_RESERVED,
			},
		}).MarshalVT()
		if err != nil {
			t.Fatalf("marshal ensure binding response: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(respBody)
	}))
	defer srv.Close()

	priv, pid := generateTestKeypair(t)
	cli := NewSessionClient(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid.String())

	binding, err := cli.EnsureAccountSObjectBinding(context.Background(), "account-settings")
	if err != nil {
		t.Fatalf("EnsureAccountSObjectBinding: %v", err)
	}
	if binding.GetPurpose() != "account-settings" {
		t.Fatalf("unexpected binding purpose: %q", binding.GetPurpose())
	}
	if binding.GetSoId() != "so-123" {
		t.Fatalf("unexpected binding so id: %q", binding.GetSoId())
	}
	if binding.GetState() != api.AccountSObjectBindingState_ACCOUNT_SOBJECT_BINDING_STATE_RESERVED {
		t.Fatalf("unexpected binding state: %v", binding.GetState())
	}
}

// TestFinalizeAccountSObjectBinding_Success checks finalization of the account object binding.
func TestFinalizeAccountSObjectBinding_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/api/account/sobject-binding/finalize" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("unexpected content type: %s", r.Header.Get("Content-Type"))
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		req := &api.FinalizeAccountSObjectBindingRequest{}
		if err := req.UnmarshalVT(body); err != nil {
			t.Fatalf("unmarshal finalize binding request: %v", err)
		}
		if req.GetPurpose() != "account-settings" {
			t.Fatalf("unexpected binding purpose: %q", req.GetPurpose())
		}
		if req.GetSoId() != "so-123" {
			t.Fatalf("unexpected binding so id: %q", req.GetSoId())
		}

		respBody, err := (&api.FinalizeAccountSObjectBindingResponse{
			Binding: &api.AccountSObjectBinding{
				Purpose: "account-settings",
				SoId:    "so-123",
				State:   api.AccountSObjectBindingState_ACCOUNT_SOBJECT_BINDING_STATE_READY,
			},
		}).MarshalVT()
		if err != nil {
			t.Fatalf("marshal finalize binding response: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(respBody)
	}))
	defer srv.Close()

	priv, pid := generateTestKeypair(t)
	cli := NewSessionClient(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid.String())

	binding, err := cli.FinalizeAccountSObjectBinding(
		context.Background(),
		"account-settings",
		"so-123",
	)
	if err != nil {
		t.Fatalf("FinalizeAccountSObjectBinding: %v", err)
	}
	if binding.GetPurpose() != "account-settings" {
		t.Fatalf("unexpected binding purpose: %q", binding.GetPurpose())
	}
	if binding.GetSoId() != "so-123" {
		t.Fatalf("unexpected binding so id: %q", binding.GetSoId())
	}
	if binding.GetState() != api.AccountSObjectBindingState_ACCOUNT_SOBJECT_BINDING_STATE_READY {
		t.Fatalf("unexpected binding state: %v", binding.GetState())
	}
}

// TestSessionClientSeedReason verifies every tagged SessionClient request
// method attaches the expected X-Alpha-Seed-Reason header and that the full
// SeedReason taxonomy is referenced by at least one call site.
func TestSessionClientSeedReason(t *testing.T) {
	cases := []struct {
		name   string
		reason SeedReason
		call   func(t *testing.T, cli *SessionClient) error
	}{
		{
			name:   "GetSessionTicket",
			reason: SeedReasonReconnect,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.GetSessionTicket(context.Background())
				// Accept any outcome. TestSessionClientSeedReason only checks
				// header tagging.
				_ = err
				return nil
			},
		},
		{
			name:   "SyncPull",
			reason: SeedReasonColdSeed,
			call: func(t *testing.T, cli *SessionClient) error {
				// The stub body is not a catalog page. Only the header matters.
				_, _ = cli.SyncPull(context.Background(), "res-1", 0)
				return nil
			},
		},
		{
			name:   "PostOp",
			reason: SeedReasonMutation,
			call: func(t *testing.T, cli *SessionClient) error {
				return cli.PostOp(context.Background(), "so-1", []byte("op"))
			},
		},
		{
			name:   "ListSharedObjects",
			reason: SeedReasonListBootstrap,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.ListSharedObjects(context.Background())
				return err
			},
		},
		{
			name:   "GetSOState_cold",
			reason: SeedReasonColdSeed,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.GetSOState(context.Background(), "so-1", 0, SeedReasonColdSeed)
				return err
			},
		},
		{
			name:   "GetSOState_gap",
			reason: SeedReasonGapRecovery,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.GetSOState(context.Background(), "so-1", 5, SeedReasonGapRecovery)
				return err
			},
		},
		{
			name:   "GetSOState_reconnect",
			reason: SeedReasonReconnect,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.GetSOState(context.Background(), "so-1", 5, SeedReasonReconnect)
				return err
			},
		},
		{
			name:   "GetConfigChain",
			reason: SeedReasonConfigChainVerify,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.GetConfigChain(context.Background(), "so-1")
				return err
			},
		},
		{
			name:   "GetSORecoveryEnvelope",
			reason: SeedReasonRejoin,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.GetSORecoveryEnvelope(context.Background(), "so-1")
				// 500 without a valid body surfaces as unmarshal-ish errors.
				// Tolerate any error.
				_ = err
				return nil
			},
		},
		{
			name:   "ListSORecoveryEntityKeypairs",
			reason: SeedReasonRejoin,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.ListSORecoveryEntityKeypairs(context.Background(), "so-1")
				_ = err
				return nil
			},
		},
		{
			name:   "ListOrganizations",
			reason: SeedReasonListBootstrap,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.ListOrganizations(context.Background())
				return err
			},
		},
		{
			name:   "DeleteOrganization",
			reason: SeedReasonMutation,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.DeleteOrganization(context.Background(), "org-1")
				return err
			},
		},
		{
			name:   "SelfRevoke",
			reason: SeedReasonMutation,
			call: func(t *testing.T, cli *SessionClient) error {
				return cli.SelfRevoke(context.Background())
			},
		},
		{
			name:   "RevokeOrgInvite",
			reason: SeedReasonMutation,
			call: func(t *testing.T, cli *SessionClient) error {
				_, err := cli.RevokeOrgInvite(context.Background(), "org-1", "inv-1")
				return err
			},
		},
	}

	seen := make(map[SeedReason]bool)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Serve every route, recording the seed reason of the request.
			var gotReason string
			var hit bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Record the request.
				gotReason = r.Header.Get(SeedReasonHeader)
				hit = true

				// Answer with the response the route's client decodes.
				if strings.HasSuffix(r.URL.Path, "/op") {
					body, _ := (&api.SubmitOpResponse{Seqno: 1}).MarshalVT()
					w.Header().Set("Content-Type", "application/octet-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(body)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/delete") {
					body, _ := (&api.OrgDeleteResponse{Id: "org-1"}).MarshalVT()
					w.Header().Set("Content-Type", "application/octet-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(body)
					return
				}
				if strings.Contains(r.URL.Path, "/invite/") {
					body, _ := (&api.CancelOrgInviteResponse{InviteId: "inv-1"}).MarshalVT()
					w.Header().Set("Content-Type", "application/octet-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(body)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("{}"))
			}))
			defer srv.Close()

			// Call the route with a new session client.
			priv, pid := generateTestKeypair(t)
			cli := NewSessionClient(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid.String())
			if err := tc.call(t, cli); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}

			// Require the call to reach the server with its seed reason.
			if !hit {
				t.Fatalf("%s: server not reached", tc.name)
			}
			if gotReason != string(tc.reason) {
				t.Fatalf("%s: X-Alpha-Seed-Reason = %q, want %q", tc.name, gotReason, tc.reason)
			}
			seen[tc.reason] = true
		})
	}

	for _, r := range SeedReasons {
		if !seen[r] {
			t.Errorf("SeedReason %q not referenced by any tested SessionClient call site", r)
		}
	}
}
