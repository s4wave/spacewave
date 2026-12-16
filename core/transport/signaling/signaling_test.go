package signaling

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/go-websocket"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/core/transport/reqsig"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// TestSignaling checks that a ticket goes only to an admitted peer that
// signed for the configured service, and that two admitted peers open a
// direct link through signaling: one admitted elsewhere, as a PC by its
// device socket, the other by a peer socket.
func TestSignaling(t *testing.T) {
	// Serve signaling for the peers in online.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	var mtx sync.Mutex
	online := make(map[peer.ID]bool)
	signaling := New(le, func(_ context.Context, pid peer.ID) bool {
		mtx.Lock()
		defer mtx.Unlock()
		return online[pid]
	}, "test-signaling")
	mux := http.NewServeMux()
	mux.HandleFunc(ticketPath, signaling.ServeTicket)
	mux.HandleFunc(socketPath, signaling.ServeSocket)
	mux.HandleFunc(peerPath, signaling.ServePeer)
	server := httptest.NewServer(mux)
	defer server.Close()

	// Give both peers a key.
	keys := make([]crypto.PrivKey, 2)
	ids := make([]peer.ID, 2)
	var err error
	for i := range keys {
		keys[i], _, err = crypto.GenerateEd25519Key(nil)
		if err != nil {
			t.Fatal(err)
		}
		if ids[i], err = peer.IDFromPrivateKey(keys[i]); err != nil {
			t.Fatal(err)
		}
	}

	// request asks for a ticket for the first peer signed under env.
	request := func(env string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, ticketPath, nil)
		if err := transport.SignHTTPRequest(r, nil, keys[0], ids[0], env); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		signaling.ServeTicket(w, r)
		return w
	}

	// A peer admitted nowhere is refused with a status it retries. Once
	// admitted it gets a ticket, but not for a signature made for another
	// service.
	if w := request("test-signaling"); w.Code != http.StatusForbidden {
		t.Fatal("offline peer got", w.Code)
	}
	mtx.Lock()
	online[ids[0]] = true
	mtx.Unlock()
	if w := request("spacewave"); w.Code != http.StatusForbidden {
		t.Fatal("foreign signature got", w.Code)
	}
	w := request("test-signaling")
	var ticket api.SignalTicketResponse
	if err := ticket.UnmarshalVT(w.Body.Bytes()); w.Code != http.StatusOK || err != nil || ticket.GetToken() == "" {
		t.Fatal("admitted peer got", w.Code, w.Body.String(), err)
	}

	// Redeeming a ticket consumes it before the signaling socket starts.
	endpoint := "ws" + strings.TrimPrefix(server.URL, "http") + socketPath + "?tk=" + ticket.GetToken()
	firstSocket, _, err := websocket.Dial(ctx, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = firstSocket.CloseNow()
	if reused, response, err := websocket.Dial(ctx, endpoint, nil); err == nil {
		_ = reused.CloseNow()
		t.Fatal("a redeemed ticket opened another socket")
	} else if response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("reused ticket: %v %v", response, err)
	}

	// A ticket that expired while its caller waited cannot open a socket.
	expired := request("test-signaling")
	var old api.SignalTicketResponse
	if err := old.UnmarshalVT(expired.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	signaling.mtx.Lock()
	issued := signaling.tickets[old.GetToken()]
	issued.expires = time.Now().Add(-time.Second)
	signaling.tickets[old.GetToken()] = issued
	signaling.mtx.Unlock()
	expiredEndpoint := "ws" + strings.TrimPrefix(server.URL, "http") + socketPath + "?tk=" + old.GetToken()
	if socket, response, err := websocket.Dial(ctx, expiredEndpoint, nil); err == nil {
		_ = socket.CloseNow()
		t.Fatal("an expired ticket opened a socket")
	} else if response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("expired ticket: %v %v", response, err)
	}

	// A signature cannot claim a different peer from the key that signed it.
	forged := httptest.NewRequest(http.MethodPost, ticketPath, nil)
	if err := transport.SignHTTPRequest(forged, nil, keys[0], ids[0], "test-signaling"); err != nil {
		t.Fatal(err)
	}
	forged.Header.Set("X-Peer-ID", ids[1].String())
	refused := httptest.NewRecorder()
	signaling.ServeTicket(refused, forged)
	if refused.Code != http.StatusForbidden {
		t.Fatal("forged peer got", refused.Code)
	}

	// Admit the second peer by a peer socket its key signed.
	signed := httptest.NewRequest(http.MethodGet, peerPath, nil)
	if err := transport.SignHTTPRequest(signed, nil, keys[1], ids[1], "test-signaling"); err != nil {
		t.Fatal(err)
	}
	socket, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+peerPath, &websocket.DialOptions{HTTPHeader: signed.Header})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.CloseNow()

	// The production transport clients redeem tickets and exchange offers.
	nodes := make([]*transport.SessionTransport, 2)
	stopped := make(chan error, 2)
	for i, key := range keys {
		b, _, err := core.NewCoreBus(ctx, le)
		if err != nil {
			t.Fatal(err)
		}
		node, err := transport.NewSessionTransport(le, b, key, server.URL, "test-signaling")
		if err != nil {
			t.Fatal(err)
		}
		nodes[i] = node
		go func() { stopped <- node.Execute(ctx) }()
		if err := node.AwaitReady(ctx); err != nil {
			t.Fatal(err)
		}
	}
	_, release, err := link.EstablishLinkWithPeerEx(ctx, nodes[1].GetChildBus(), ids[1], ids[0], false)
	if err != nil {
		t.Fatal(err)
	}
	if release == nil {
		t.Fatal("signaling did not establish a link")
	}
	release()

	// Both transports must exit after cancellation, releasing their sockets.
	cancel()
	for range nodes {
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("transport did not stop")
		}
	}
}

// TestSignalingPostQuantumKeyOnMiss checks that a post-quantum peer naming
// itself by peer ID alone is answered 401 peer_key_required rather than 403,
// that only an admitted peer's upload with its own bundle is cached, that the
// transport signer then uploads once and reuses the cached key, and that a
// server losing the key stops the signer after one upload.
func TestSignalingPostQuantumKeyOnMiss(t *testing.T) {
	// Serve signaling for the peers in online, counting key uploads.
	const env = "test-signaling"
	le := logrus.NewEntry(logrus.New())
	var mtx sync.Mutex
	online := make(map[peer.ID]bool)
	signaling := New(le, func(_ context.Context, pid peer.ID) bool {
		mtx.Lock()
		defer mtx.Unlock()
		return online[pid]
	}, env)

	// Mount the ticket and key upload routes, counting uploads.
	var uploads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc(ticketPath, signaling.ServeTicket)
	mux.HandleFunc(reqsig.PeerKeyBundlePath, func(w http.ResponseWriter, r *http.Request) {
		uploads.Add(1)
		signaling.ServeKeyBundle(w, r)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	// Give the peer and a second peer post-quantum keys.
	priv, pid, _ := newBundleKey(t)
	_, otherPID, otherBundle := newBundleKey(t)

	// ticket asks base for a ticket through the transport signer.
	ticket := func(base string) (*http.Response, error) {
		// Send an unsigned ticket request for the signer to sign and send.
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+ticketPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		return transport.DoSignedHTTPRequest(http.DefaultClient, nil, base+reqsig.PeerKeyBundlePath, req, nil, priv, pid, env)
	}

	// A compact request whose key the server lacks gets peer_key_required.
	r := httptest.NewRequest(http.MethodPost, ticketPath, nil)
	if err := transport.SignHTTPRequest(r, nil, priv, pid, env); err != nil {
		t.Fatal(err)
	}
	if r.Header.Get(reqsig.HeaderPeerKeyBundle) != "" || r.Header.Get(reqsig.HeaderPeerPubKey) != "" {
		t.Fatal("compact request carries key headers")
	}
	w := httptest.NewRecorder()
	signaling.ServeTicket(w, r)
	if ce := clouderror.Parse(w.Code, w.Body.Bytes()); w.Code != http.StatusUnauthorized || ce.Code != reqsig.CodePeerKeyRequired {
		t.Fatalf("miss got %d %q", w.Code, w.Body.String())
	}

	// A peer admitted nowhere cannot cache its key, and its refused upload
	// reaches the transport as an error it retries, never a 401.
	if _, err := ticket(server.URL); !errors.Is(err, reqsig.ErrPeerKeyUploadRefused) {
		t.Fatalf("unadmitted upload: %v", err)
	}
	if n := signaling.keys.Len(); n != 0 || uploads.Load() != 1 {
		t.Fatalf("unadmitted: cached %d keys after %d uploads", n, uploads.Load())
	}

	// An admitted peer cannot cache another peer's bundle under its ID.
	mtx.Lock()
	online[pid] = true
	online[otherPID] = true
	mtx.Unlock()
	forged, err := (&api.PutPeerKeyBundleRequest{KeyBundle: otherBundle}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	fr := httptest.NewRequest(http.MethodPost, reqsig.PeerKeyBundlePath, bytes.NewReader(forged))
	if err := transport.SignHTTPRequest(fr, forged, priv, pid, env); err != nil {
		t.Fatal(err)
	}
	fw := httptest.NewRecorder()
	signaling.ServeKeyBundle(fw, fr)
	if fw.Code == http.StatusOK || fw.Code == http.StatusUnauthorized || signaling.keys.Len() != 0 {
		t.Fatalf("forged upload got %d, cached %d", fw.Code, signaling.keys.Len())
	}

	// The admitted peer uploads once, then names itself by ID alone.
	for i := range 2 {
		resp, err := ticket(server.URL)
		if err != nil {
			t.Fatalf("ticket %d: %v", i, err)
		}
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var issued api.SignalTicketResponse
		if err != nil || resp.StatusCode != http.StatusOK || issued.UnmarshalVT(data) != nil || issued.GetToken() == "" {
			t.Fatalf("ticket %d: %d %v", i, resp.StatusCode, err)
		}
	}
	if n := uploads.Load(); n != 2 || signaling.keys.Len() != 1 {
		t.Fatalf("admitted: %d uploads, %d cached keys; want 2, 1", n, signaling.keys.Len())
	}

	// A server that accepts the upload but never holds the key misses twice;
	// the signer stops after its one upload instead of looping.
	lossy := New(le, func(context.Context, peer.ID) bool { return true }, env)
	var lossySends, lossyUploads atomic.Int32
	lossyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == reqsig.PeerKeyBundlePath {
			lossyUploads.Add(1)
			return
		}
		lossySends.Add(1)
		lossy.ServeTicket(w, r)
	}))
	defer lossyServer.Close()
	if _, err := ticket(lossyServer.URL); !errors.Is(err, reqsig.ErrPeerKeyRequired) {
		t.Fatalf("lost key: %v", err)
	}
	if sends, ups := lossySends.Load(), lossyUploads.Load(); sends != 2 || ups != 1 {
		t.Fatalf("lost key: %d sends, %d uploads; want 2, 1", sends, ups)
	}
}

// TestServeTicketBodyBundle checks that ServeTicket verifies a post-quantum
// peer carrying its PeerKeyBundle in SignalTicketRequest without caching it,
// and refuses oversized or malformed ticket bodies.
func TestServeTicketBodyBundle(t *testing.T) {
	// Serve ticket requests for an admitted post-quantum peer with no upload route.
	const env = "test-signaling-body"
	le := logrus.NewEntry(logrus.New())
	priv, pid, bundle := newBundleKey(t)
	s := New(le, func(context.Context, peer.ID) bool { return true }, env)
	srv := httptest.NewServer(http.HandlerFunc(s.ServeTicket))
	defer srv.Close()

	// A compact request carrying SignalTicketRequest.KeyBundle succeeds on the
	// first send and leaves the key cache empty.
	body, err := (&api.SignalTicketRequest{KeyBundle: bundle}).MarshalVT()
	if err != nil {
		t.Fatalf("marshal ticket request: %v", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+ticketPath, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if err := transport.SignHTTPRequest(req, body, priv, pid, env); err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("body bundle ticket status = %d, want 200", resp.StatusCode)
	}
	if s.keys.Len() != 0 {
		t.Fatalf("key cache holds %d entries after body bundle, want 0", s.keys.Len())
	}

	// An oversized body is refused with 403.
	big := make([]byte, reqsig.PeerKeyBundleBodyLimit+1)
	bigReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+ticketPath, bytes.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	if err := transport.SignHTTPRequest(bigReq, big, priv, pid, env); err != nil {
		t.Fatal(err)
	}
	bigResp, err := http.DefaultClient.Do(bigReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = bigResp.Body.Close()
	if bigResp.StatusCode != http.StatusForbidden {
		t.Fatalf("oversized body status = %d, want 403", bigResp.StatusCode)
	}

	// A malformed protobuf body is refused with 403.
	bad := []byte{0xff, 0xff, 0xff}
	badReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+ticketPath, bytes.NewReader(bad))
	if err != nil {
		t.Fatal(err)
	}
	if err := transport.SignHTTPRequest(badReq, bad, priv, pid, env); err != nil {
		t.Fatal(err)
	}
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("malformed body status = %d, want 403", badResp.StatusCode)
	}
}

// newBundleKey returns a post-quantum bundle key, its peer ID and bundle.
func newBundleKey(t *testing.T) (crypto.PrivKey, peer.ID, *peer.PeerKeyBundle) {
	// Generate the identity and wrap its signing and KEM keys with the bundle.
	t.Helper()
	sigPriv, kemPriv, bundle, pid, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	return peer.WrapBundlePrivKey(sigPriv, kemPriv, bundle), pid, bundle
}

// ticketPath is a client contract route, as are socketPath and peerPath.
// The application mounts the handlers.
const (
	ticketPath = "/api/signal/ticket"
	socketPath = "/api/signal/ws"
	peerPath   = "/api/signal/peer"
)
