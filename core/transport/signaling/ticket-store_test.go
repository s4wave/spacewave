package signaling

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// ticketRequester asks one Signaling for tickets as an admitted peer.
type ticketRequester struct {
	// s is the service under test.
	s *Signaling
	// key signs the requests of id.
	key crypto.PrivKey
	// id is the requesting peer.
	id peer.ID
}

// newTicketRequester builds a service that admits every peer and holds live
// unredeemed tickets.
func newTicketRequester(tb testing.TB, live int) *ticketRequester {
	// Give the requesting peer a key.
	tb.Helper()
	key, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		tb.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		tb.Fatal(err)
	}

	// Fill the service with tickets that outlive the test.
	s := New(logrus.NewEntry(logrus.New()), func(context.Context, peer.ID) bool { return true }, "test-signaling")
	expires := time.Now().Add(time.Hour)
	for i := range live {
		s.tickets[strconv.Itoa(i)] = ticket{peer: id, expires: expires}
	}
	return &ticketRequester{s: s, key: key, id: id}
}

// request requires one ticket and returns the time the service took.
func (r *ticketRequester) request(tb testing.TB) time.Duration {
	// Sign the request outside the measured time.
	tb.Helper()
	req := httptest.NewRequest(http.MethodPost, ticketPath, nil)
	if err := transport.SignHTTPRequest(req, nil, r.key, r.id, "test-signaling"); err != nil {
		tb.Fatal(err)
	}

	// Serve it.
	w := httptest.NewRecorder()
	start := time.Now()
	r.s.ServeTicket(w, req)
	took := time.Since(start)
	if w.Code != http.StatusOK {
		tb.Fatalf("ticket request got status %d", w.Code)
	}
	return took
}

// TestServeTicketCostIgnoresLiveTickets checks that issuing a ticket does not
// slow down with the number of live tickets, which any admitted peer can raise.
func TestServeTicketCostIgnoresLiveTickets(t *testing.T) {
	// Take the fastest of several requests, which filters out scheduling delay.
	fastest := func(live int) time.Duration {
		r := newTicketRequester(t, live)
		best := r.request(t)
		for range 20 {
			best = min(best, r.request(t))
		}
		return best
	}

	// Compare an empty service with a full one.
	empty, full := fastest(0), fastest(500_000)
	t.Logf("empty %s, full %s", empty, full)
	if full > 5*empty {
		t.Fatalf("a ticket took %s with 500000 live tickets and %s with none", full, empty)
	}
}

// TestServeTicketDropsExpired checks that a later request frees the tickets
// that expired.
func TestServeTicketDropsExpired(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Issue tickets at two times.
		r := newTicketRequester(t, 0)
		for range 3 {
			r.request(t)
		}
		time.Sleep(ticketLifetime / 2)
		r.request(t)

		// The first tickets have expired and the later one has not.
		time.Sleep(ticketLifetime/2 + time.Second)
		r.request(t)
		if n := len(r.s.tickets); n != 2 {
			t.Fatalf("service holds %d tickets, want 2", n)
		}
	})
}

// BenchmarkServeTicket measures issuing a ticket beside live unredeemed ones.
func BenchmarkServeTicket(b *testing.B) {
	for _, live := range []int{10_000, 100_000} {
		b.Run("live="+strconv.Itoa(live), func(b *testing.B) {
			r := newTicketRequester(b, live)
			for b.Loop() {
				r.request(b)
			}
		})
	}
}
