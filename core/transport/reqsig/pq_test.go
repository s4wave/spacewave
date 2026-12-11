package reqsig

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"testing"
	"time"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

func TestVerifyMLDSA65RequestSignature(t *testing.T) {
	// Generate an ML-DSA-65 signing key with a compact SHA-256 peer ID.
	priv, pub, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peer.IDFromPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pubBytes, err := crypto.MarshalPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}

	// Build and sign an HTTP request payload.
	now := time.Unix(1_765_000_000, 0)
	body := []byte(`{"action":"pq-admin-check"}`)
	digest := sha256.Sum256(body)
	payload, err := (&api.SigningPayload{
		EnvPrefix:     "spacewave-prod",
		Method:        http.MethodPost,
		Path:          "/api/admin/status",
		TimestampMs:   now.UnixMilli(),
		ContentLength: int64(len(body)),
		BodyHashHex:   hex.EncodeToString(digest[:]),
	}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	sig, err := priv.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}

	// Verify with X-Peer-PubKey header.
	req, err := http.NewRequest(http.MethodPost, "https://spacewave.app/api/admin/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Peer-ID", pid.String())
	req.Header.Set("X-Peer-PubKey", base64.StdEncoding.EncodeToString(pubBytes))
	req.Header.Set("X-Timestamp", strconv.FormatInt(now.UnixMilli(), 10))
	req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(sig))

	gotID, err := Verify(req, body, "spacewave-prod", now)
	if err != nil || gotID != pid {
		t.Fatalf("Verify ML-DSA-65 failed: gotID=%v err=%v", gotID, err)
	}

	// Verify tampered body is rejected.
	if _, err := Verify(req, []byte("tampered"), "spacewave-prod", now); err == nil {
		t.Fatal("expected tampered body to fail Verify")
	}
}

func TestVerifyPQBundleRequestSignature(t *testing.T) {
	// Generate a PQ PeerKeyBundle identity and marshal its bundle and signing pubkey.
	sigPriv, _, bundle, pid, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	bundleBytes, err := bundle.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	pubBytes, err := crypto.MarshalPublicKey(sigPriv.GetPublic())
	if err != nil {
		t.Fatal(err)
	}

	// Build and sign an HTTP request payload.
	now := time.Unix(1_765_000_000, 0)
	body := []byte(`{"code":"TEST"}`)
	digest := sha256.Sum256(body)
	payload, err := (&api.SigningPayload{
		EnvPrefix:     "spacewave",
		Method:        http.MethodPost,
		Path:          "/api/pair",
		TimestampMs:   now.UnixMilli(),
		ContentLength: int64(len(body)),
		BodyHashHex:   hex.EncodeToString(digest[:]),
	}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	sig, err := sigPriv.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}

	// Verify with X-Peer-Key-Bundle + X-Peer-PubKey headers.
	req, err := http.NewRequest(http.MethodPost, "https://spacewave.app/api/pair", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Peer-ID", pid.String())
	req.Header.Set("X-Peer-Key-Bundle", base64.StdEncoding.EncodeToString(bundleBytes))
	req.Header.Set("X-Peer-PubKey", base64.StdEncoding.EncodeToString(pubBytes))
	req.Header.Set("X-Timestamp", strconv.FormatInt(now.UnixMilli(), 10))
	req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(sig))
	gotID, err := Verify(req, body, "spacewave", now)
	if err != nil || gotID != pid {
		t.Fatalf("Verify PQ bundle failed: gotID=%v err=%v", gotID, err)
	}

	// Reject a mismatched X-Peer-PubKey header alongside a valid bundle.
	_, otherPub, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPubBytes, err := crypto.MarshalPublicKey(otherPub)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Peer-PubKey", base64.StdEncoding.EncodeToString(otherPubBytes))
	if _, err := Verify(req, body, "spacewave", now); err == nil {
		t.Fatal("expected mismatched X-Peer-PubKey to fail Verify")
	}
}
