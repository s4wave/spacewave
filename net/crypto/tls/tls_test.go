package p2ptls

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"net"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

func TestIdentityHandshakeWithEd25519CertificateKey(t *testing.T) {
	// Create the client and server peer identities for the TLS handshake.
	clientPriv := generateHostKey(t)
	serverPriv := generateHostKey(t)
	clientID := peerIDFromPrivateKey(t, clientPriv)
	serverID := peerIDFromPrivateKey(t, serverPriv)
	clientIdentity := newIdentity(t, clientPriv)
	serverIdentity := newIdentity(t, serverPriv)

	// Require Ed25519 keys in both generated TLS certificates.
	assertEd25519CertificateKey(t, clientIdentity)
	assertEd25519CertificateKey(t, serverIdentity)

	// Connect the peer-specific TLS configurations through an in-memory stream.
	clientConf, serverKeyCh := clientIdentity.ConfigForPeer(serverID)
	serverConf, clientKeyCh := serverIdentity.ConfigForPeer(clientID)
	var offered []tls.CurveID
	serverConf.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		offered = slices.Clone(hello.SupportedCurves)
		return nil, nil
	}
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	// Wrap both stream ends with TLS and retain their cleanup.
	clientTLS := tls.Client(clientConn, clientConf)
	defer clientTLS.Close()
	serverTLS := tls.Server(serverConn, serverConf)
	defer serverTLS.Close()

	// Complete the client and server handshakes concurrently.
	errCh := make(chan error, 2)
	go func() {
		errCh <- serverTLS.Handshake()
	}()
	go func() {
		errCh <- clientTLS.Handshake()
	}()
	for range 2 {
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	}

	// Verify that each handshake publishes the authenticated remote peer key
	// and negotiates hybrid post-quantum X25519MLKEM768 key exchange.
	assertPeerKey(t, serverKeyCh, serverPriv.GetPublic(), "server")
	assertPeerKey(t, clientKeyCh, clientPriv.GetPublic(), "client")
	if got := clientTLS.ConnectionState().CurveID; got != tls.X25519MLKEM768 {
		t.Fatalf("client negotiated CurveID = %v, want %v", got, tls.X25519MLKEM768)
	}
	if got := serverTLS.ConnectionState().CurveID; got != tls.X25519MLKEM768 {
		t.Fatalf("server negotiated CurveID = %v, want %v", got, tls.X25519MLKEM768)
	}

	// Require only key exchanges that a browser peer computes.
	if !slices.Equal(offered, []tls.CurveID{tls.X25519MLKEM768, tls.X25519}) {
		t.Fatalf("client offered %v", offered)
	}
}

func TestIdentityHandshakeWithMLDSA65CertificateKey(t *testing.T) {
	// Create ML-DSA-65 client and server peer identities with compact SHA-256 peer IDs.
	clientPriv, _, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverPriv, _, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientID := peerIDFromPrivateKey(t, clientPriv)
	serverID := peerIDFromPrivateKey(t, serverPriv)
	clientIdentity := newIdentity(t, clientPriv)
	serverIdentity := newIdentity(t, serverPriv)

	// Require ephemeral ML-DSA-65 keys in both generated TLS certificates.
	if _, ok := clientIdentity.config.Certificates[0].PrivateKey.(*mldsa.PrivateKey); !ok {
		t.Fatalf("client cert key type = %T, want *mldsa.PrivateKey", clientIdentity.config.Certificates[0].PrivateKey)
	}
	if _, ok := serverIdentity.config.Certificates[0].PrivateKey.(*mldsa.PrivateKey); !ok {
		t.Fatalf("server cert key type = %T, want *mldsa.PrivateKey", serverIdentity.config.Certificates[0].PrivateKey)
	}

	// Run a mutual TLS 1.3 handshake over an in-memory pipe.
	clientConf, serverKeyCh := clientIdentity.ConfigForPeer(serverID)
	serverConf, clientKeyCh := serverIdentity.ConfigForPeer(clientID)
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	clientTLS := tls.Client(clientConn, clientConf)
	defer clientTLS.Close()
	serverTLS := tls.Server(serverConn, serverConf)
	defer serverTLS.Close()

	errCh := make(chan error, 2)
	go func() {
		errCh <- serverTLS.Handshake()
	}()
	go func() {
		errCh <- clientTLS.Handshake()
	}()
	for range 2 {
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	}

	// Verify both peer identities and hybrid X25519MLKEM768 key exchange.
	assertPeerKey(t, serverKeyCh, serverPriv.GetPublic(), "server")
	assertPeerKey(t, clientKeyCh, clientPriv.GetPublic(), "client")
	if got := clientTLS.ConnectionState().CurveID; got != tls.X25519MLKEM768 {
		t.Fatalf("client negotiated CurveID = %v, want %v", got, tls.X25519MLKEM768)
	}
	if got := serverTLS.ConnectionState().CurveID; got != tls.X25519MLKEM768 {
		t.Fatalf("server negotiated CurveID = %v, want %v", got, tls.X25519MLKEM768)
	}
}

func TestIdentityHandshakeExchangesPeerKeyBundles(t *testing.T) {
	// Create ML-DSA-65 + X-Wing PeerKeyBundles for both peers.
	clientSig, _, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, clientKemPub, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientBundle, err := peer.NewPeerKeyBundle(clientSig, clientKemPub)
	if err != nil {
		t.Fatal(err)
	}
	clientBundleID, err := peer.IDFromBundle(clientBundle)
	if err != nil {
		t.Fatal(err)
	}

	serverSig, _, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, serverKemPub, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverBundle, err := peer.NewPeerKeyBundle(serverSig, serverKemPub)
	if err != nil {
		t.Fatal(err)
	}
	serverBundleID, err := peer.IDFromBundle(serverBundle)
	if err != nil {
		t.Fatal(err)
	}

	// Wire each side with its bundle and a fresh MemoryKeyResolver.
	clientResolver := peer.NewMemoryKeyResolver()
	serverResolver := peer.NewMemoryKeyResolver()
	clientIdentity, err := NewIdentity(clientSig, WithKeyBundle(clientBundle), WithKeyResolver(clientResolver))
	if err != nil {
		t.Fatal(err)
	}
	serverIdentity, err := NewIdentity(serverSig, WithKeyBundle(serverBundle), WithKeyResolver(serverResolver))
	if err != nil {
		t.Fatal(err)
	}

	// Verify the compact ML-DSA-65 + PeerKeyBundle certificate stays well below
	// QUIC's 16 KiB crypto stream limit (cert + 3,309-byte CertificateVerify + framing).
	const maxQUICBundleCertDER = 12000
	if got := len(clientIdentity.config.Certificates[0].Certificate[0]); got > maxQUICBundleCertDER {
		t.Fatalf("client PQ bundle cert DER = %d bytes, want <= %d for QUIC 16 KiB crypto stream", got, maxQUICBundleCertDER)
	}

	// Authenticate by bundle-derived SHA-256 peer IDs over TLS 1.3.
	clientConf, _ := clientIdentity.ConfigForPeer(serverBundleID)
	serverConf, _ := serverIdentity.ConfigForPeer(clientBundleID)
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	clientTLS := tls.Client(clientConn, clientConf)
	defer clientTLS.Close()
	serverTLS := tls.Server(serverConn, serverConf)
	defer serverTLS.Close()

	errCh := make(chan error, 2)
	go func() { errCh <- serverTLS.Handshake() }()
	go func() { errCh <- clientTLS.Handshake() }()
	for range 2 {
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	}

	// Both sides must now hold each other's verified X-Wing KEM key in their KeyResolver.
	gotServerKem, err := clientResolver.ResolveKEMKey(serverBundleID)
	if err != nil || !gotServerKem.Equals(serverKemPub) {
		t.Fatalf("client resolver did not receive server X-Wing KEM key: err=%v", err)
	}
	gotClientKem, err := serverResolver.ResolveKEMKey(clientBundleID)
	if err != nil || !gotClientKem.Equals(clientKemPub) {
		t.Fatalf("server resolver did not receive client X-Wing KEM key: err=%v", err)
	}

	// Dialing a bundle-bearing peer by its non-bundle IDFromPublicKey must fail
	// so ConfigForPeer and DetermineSessionIdentity never disagree. Use loopback
	// TCP rather than unbuffered net.Pipe so TLS alert writes never deadlock.
	rawServerID, err := peer.IDFromPublicKey(serverSig.GetPublic())
	if err != nil {
		t.Fatal(err)
	}
	mismatchClientConf, _ := clientIdentity.ConfigForPeer(rawServerID)
	mismatchServerConf, _ := serverIdentity.ConfigForPeer(clientBundleID)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	serverErrCh := make(chan error, 1)
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			serverErrCh <- acceptErr
			return
		}
		defer conn.Close()
		serverErrCh <- tls.Server(conn, mismatchServerConf).Handshake()
	}()
	clientConn2, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn2.Close()
	clientErr := tls.Client(clientConn2, mismatchClientConf).Handshake()
	serverErr := <-serverErrCh
	if clientErr == nil && serverErr == nil {
		t.Fatal("expected bundle-bearing certificate to be rejected when dialing raw IDFromPublicKey")
	}
}

func generateHostKey(t *testing.T) crypto.PrivKey {
	t.Helper()
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

func peerIDFromPrivateKey(t *testing.T, priv crypto.PrivKey) peer.ID {
	t.Helper()
	id, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func newIdentity(t *testing.T, priv crypto.PrivKey) *Identity {
	t.Helper()
	identity, err := NewIdentity(priv)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func assertEd25519CertificateKey(t *testing.T, identity *Identity) {
	t.Helper()
	if len(identity.config.Certificates) != 1 {
		t.Fatalf("certificate count = %d", len(identity.config.Certificates))
	}
	if _, ok := identity.config.Certificates[0].PrivateKey.(ed25519.PrivateKey); !ok {
		t.Fatalf("certificate private key type = %T", identity.config.Certificates[0].PrivateKey)
	}
}

func assertPeerKey(t *testing.T, ch <-chan crypto.PubKey, want crypto.PubKey, label string) {
	t.Helper()
	got, ok := <-ch
	if !ok {
		t.Fatalf("%s peer key channel closed without a key", label)
	}
	if !got.Equals(want) {
		t.Fatalf("%s peer key did not match the expected host key", label)
	}
}
