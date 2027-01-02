package bifrost_http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/testbed"
	"github.com/sirupsen/logrus"
)

// clientIDHandler resolves HTTP handler lookups and records their client ID.
type clientIDHandler struct {
	// got is the client ID of the last lookup.
	got atomic.Value
}

// HandleDirective resolves a LookupHTTPHandler with an empty 200 response.
func (h *clientIDHandler) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(LookupHTTPHandler)
	if !ok {
		return nil, nil
	}
	h.got.Store(dir.LookupHTTPHandlerClientID())
	return directive.R(NewLookupHTTPHandlerResolver(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})), nil)
}

// TestBusHandlerSendsClientID checks that a bus lookup names the client the
// handler was built for.
func TestBusHandlerSendsClientID(t *testing.T) {
	// Attach the recording handler to a bus.
	tb, err := testbed.NewTestbed(t.Context(), logrus.NewEntry(logrus.New()), testbed.TestbedOpts{NoEcho: true, NoPeer: true})
	if err != nil {
		t.Fatal(err)
	}
	h := &clientIDHandler{}
	rel, err := tb.Bus.AddHandler(h)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Serve one request for a named client.
	NewBusHandler(tb.Bus, "test-client", true).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if got := h.got.Load(); got != "test-client" {
		t.Fatalf("lookup client ID = %v, want test-client", got)
	}
}

// TestHTTPHandlerReleasesAfterPanic checks that a handler which aborts its
// response by panicking, as httputil.ReverseProxy does, is still released.
func TestHTTPHandlerReleasesAfterPanic(t *testing.T) {
	// Build a handler that aborts, and count its releases.
	released := make(chan struct{}, 1)
	handler := NewHTTPHandler(t.Context(), func(context.Context, func()) (http.Handler, func(), error) {
		return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		}), func() { released <- struct{}{} }, nil
	})

	// The panic reaches the server.
	func() {
		defer func() {
			if r := recover(); r != http.ErrAbortHandler {
				t.Errorf("recovered %v, want http.ErrAbortHandler", r)
			}
		}()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()

	// The handler was released on the way out.
	select {
	case <-released:
	default:
		t.Fatal("the handler is still held after its panic")
	}
}
