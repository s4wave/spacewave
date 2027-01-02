package bifrost_http

import (
	"net/http"

	"github.com/aperturerobotics/controllerbus/bus"
)

// BusHandler implements http.Handler by calling LookupHTTPHandler.
type BusHandler struct {
	// b is the bus to use for lookups.
	b bus.Bus
	// clientID is the client id to use for lookups.
	clientID string
	// notFoundIfIdle indicates to return 404 not found if the lookup is idle.
	notFoundIfIdle bool
}

// NewBusHandler constructs a new bus-backed HTTP handler.
func NewBusHandler(b bus.Bus, clientID string, notFoundIfIdle bool) *BusHandler {
	return &BusHandler{
		b:              b,
		clientID:       clientID,
		notFoundIfIdle: notFoundIfIdle,
	}
}

// ServeHTTP serves the http request.
func (h *BusHandler) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	// Resolve the current handler for this request.
	ctx := req.Context()
	handler, _, handlerRef, err := ExLookupFirstHTTPHandler(
		ctx,
		h.b,
		req.Method,
		req.URL,
		h.clientID,
		h.notFoundIfIdle,
		nil,
	)
	if handlerRef != nil {
		defer handlerRef.Release()
	}

	// Return resolution errors to the caller.
	if err != nil {
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		rw.WriteHeader(500)
		_, _ = rw.Write([]byte(err.Error())) //nolint:gosec // internal error, not user-controlled
		return
	}

	// Return not-found when no handler reference is available.
	if handlerRef == nil {
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		rw.WriteHeader(404)
		_, _ = rw.Write([]byte("404 not found"))
		return
	}

	// Delegate the request to the resolved handler.
	handler.ServeHTTP(rw, req)
}

// _ is a type assertion
var _ http.Handler = (*BusHandler)(nil)
