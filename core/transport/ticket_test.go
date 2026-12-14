package transport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/transport/reqsig"
	"github.com/s4wave/spacewave/core/transport/signaling"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

func TestSignalURL(t *testing.T) {
	tests := []struct {
		name string
		base string
		want string
	}{
		{
			name: "relative root",
			base: "/",
			want: "/api/signal/ticket",
		},
		{
			name: "absolute without trailing slash",
			base: "https://cloud.example",
			want: "https://cloud.example/api/signal/ticket",
		},
		{
			name: "absolute with trailing slash",
			base: "https://cloud.example/",
			want: "https://cloud.example/api/signal/ticket",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := signalURL(tt.base, "/api/signal/ticket")
			if err != nil {
				t.Fatal(err)
			}
			if got := u.String(); got != tt.want {
				t.Fatalf("signalURL(%q) = %q, want %q", tt.base, got, tt.want)
			}
		})
	}
}

func TestSignalWebSocketURL(t *testing.T) {
	tests := []struct {
		name   string
		base   string
		ticket string
		want   string
	}{
		{
			name:   "relative root",
			base:   "/",
			ticket: "ticket /?&",
			want:   "/api/signal/ws?tk=ticket+%2F%3F%26",
		},
		{
			name:   "absolute without trailing slash",
			base:   "https://cloud.example",
			ticket: "ticket",
			want:   "wss://cloud.example/api/signal/ws?tk=ticket",
		},
		{
			name:   "absolute with trailing slash",
			base:   "https://cloud.example/",
			ticket: "ticket",
			want:   "wss://cloud.example/api/signal/ws?tk=ticket",
		},
		{
			name:   "http uses ws",
			base:   "http://cloud.example",
			ticket: "ticket",
			want:   "ws://cloud.example/api/signal/ws?tk=ticket",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := signalWebSocketURL(tt.base, tt.ticket)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("signalWebSocketURL(%q, %q) = %q, want %q", tt.base, tt.ticket, got, tt.want)
			}
		})
	}
}

// TestAcquireSignalTicketSkewedClock checks that a device whose clock runs
// outside the signaling server's window is refused once, then signs at the
// server's time from the refusal's Date header and gets its ticket, and that
// later tickets succeed at the first request.
func TestAcquireSignalTicketSkewedClock(t *testing.T) {
	// Serve real signaling, recording the status of every ticket request.
	priv, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	const env = "test-signaling"
	service := signaling.New(logrus.NewEntry(logrus.New()), func(context.Context, peer.ID) bool {
		return true
	}, env)
	var mtx sync.Mutex
	var statuses []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		service.ServeTicket(rec, r)
		mtx.Lock()
		statuses = append(statuses, rec.status)
		mtx.Unlock()
	}))
	t.Cleanup(server.Close)
	takeStatuses := func() []int {
		mtx.Lock()
		defer mtx.Unlock()
		got := statuses
		statuses = nil
		return got
	}

	// Run the device's clock 11 minutes 34 seconds slow.
	clock := &serverClock{local: func() time.Time {
		return time.Now().Add(-(11*time.Minute + 34*time.Second))
	}}
	if _, err := acquireSignalTicket(t.Context(), server.URL, priv, pid, env, clock, nil); err != nil {
		t.Fatalf("first ticket: %v", err)
	}
	if got, want := takeStatuses(), []int{http.StatusForbidden, http.StatusOK}; !slices.Equal(got, want) {
		t.Fatalf("first ticket statuses = %v, want %v", got, want)
	}
	if _, err := acquireSignalTicket(t.Context(), server.URL, priv, pid, env, clock, nil); err != nil {
		t.Fatalf("second ticket: %v", err)
	}
	if got, want := takeStatuses(), []int{http.StatusOK}; !slices.Equal(got, want) {
		t.Fatalf("second ticket statuses = %v, want %v", got, want)
	}
}

// TestAcquireSignalTicketPostQuantumSignaling checks that a post-quantum
// device with a skewed clock gets its ticket from the real signaling service:
// the first request is refused for its clock rather than its key, the resend
// at the server's time misses the key cache, the bundle is uploaded once,
// and later tickets need neither.
func TestAcquireSignalTicketPostQuantumSignaling(t *testing.T) {
	// Serve real signaling and its key upload route, recording ticket
	// statuses and counting uploads.
	priv, pid := newTestBundleKey(t)
	const env = "test-signaling"
	service := signaling.New(logrus.NewEntry(logrus.New()), func(context.Context, peer.ID) bool {
		return true
	}, env)
	var mtx sync.Mutex
	var statuses []int
	uploads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Count and serve a key upload.
		if r.URL.Path == reqsig.PeerKeyBundlePath {
			mtx.Lock()
			uploads++
			mtx.Unlock()
			service.ServeKeyBundle(w, r)
			return
		}

		// Serve a ticket request, recording its status.
		rec := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		service.ServeTicket(rec, r)
		mtx.Lock()
		statuses = append(statuses, rec.status)
		mtx.Unlock()
	}))
	t.Cleanup(server.Close)

	// take returns and clears the recorded statuses and uploads.
	take := func() ([]int, int) {
		// Swap the records out under the lock.
		mtx.Lock()
		defer mtx.Unlock()
		got, n := statuses, uploads
		statuses, uploads = nil, 0
		return got, n
	}

	// Run the device's clock 11 minutes slow and acquire two tickets.
	clock := &serverClock{local: func() time.Time {
		return time.Now().Add(-11 * time.Minute)
	}}
	var keyUploads reqsig.KeyUploader
	if _, err := acquireSignalTicket(t.Context(), server.URL, priv, pid, env, clock, &keyUploads); err != nil {
		t.Fatalf("first ticket: %v", err)
	}
	got, n := take()
	if want := []int{http.StatusForbidden, http.StatusUnauthorized, http.StatusOK}; !slices.Equal(got, want) || n != 1 {
		t.Fatalf("first ticket: statuses %v, %d uploads; want %v, 1", got, n, want)
	}
	if _, err := acquireSignalTicket(t.Context(), server.URL, priv, pid, env, clock, &keyUploads); err != nil {
		t.Fatalf("second ticket: %v", err)
	}
	if got, n := take(); !slices.Equal(got, []int{http.StatusOK}) || n != 0 {
		t.Fatalf("second ticket: statuses %v, %d uploads; want [200], 0", got, n)
	}
}

// statusWriter records the status a handler writes.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
