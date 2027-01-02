package transport

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// TestAcquireSignalTicketBoundsResponse checks that a server cannot make the
// peer buffer an endless ticket response.
func TestAcquireSignalTicketBoundsResponse(t *testing.T) {
	// Answer with 64 MiB unless the peer hangs up first.
	const total = 64 << 20
	sent := make(chan int, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 64<<10)
		n := 0
		for n < total {
			wrote, err := w.Write(chunk)
			n += wrote
			if err != nil {
				break
			}
		}
		sent <- n
	}))
	defer server.Close()

	// Ask for a ticket as an Ed25519 peer.
	priv, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquireSignalTicket(t.Context(), server.URL, priv, pid, "test", &serverClock{local: time.Now}, nil); err == nil {
		t.Fatal("an oversized ticket response was accepted")
	}

	// The peer hung up long before the end.
	if n := <-sent; n >= total {
		t.Fatalf("the peer read all %d bytes", n)
	}
}
