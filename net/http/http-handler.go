package bifrost_http

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/refcount"
	"github.com/pkg/errors"
)

var errHTTPHandlerResolveTimeout = errors.New("timed out waiting for HTTP handler")

const httpHandlerResolveTimeout = 30 * time.Second

// HTTPHandler implements a HTTP handler which deduplicates with a reference count.
type HTTPHandler struct {
	// handleCtr is the refcount handle to the UnixFS.
	handleCtr *ccontainer.CContainer[http.Handler]
	// errCtr contains any error building FSHandle.
	errCtr *ccontainer.CContainer[*error]
	// rc is the refcount container.
	rc *refcount.RefCount[http.Handler]
}

// NewHTTPHandler constructs a new HTTPHandler.
//
// NOTE: if ctx == nil the handler won't work until SetContext is called.
func NewHTTPHandler(
	ctx context.Context,
	builder HTTPHandlerBuilder,
) *HTTPHandler {
	h := &HTTPHandler{
		handleCtr: ccontainer.NewCContainer[http.Handler](nil),
		errCtr:    ccontainer.NewCContainer[*error](nil),
	}
	h.rc = refcount.NewRefCount(ctx, false, h.handleCtr, h.errCtr, builder)
	return h
}

// SetContext sets the context for the HTTPHandler.
func (h *HTTPHandler) SetContext(ctx context.Context) {
	h.rc.SetContext(ctx)
}

// ServeHTTP serves a http request.
func (h *HTTPHandler) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	// Retry while the handler is released before it commits a response.
	for h.serveAttempt(rw, req) {
	}
}

// serveAttempt serves req with the current handler. It reports whether the
// handler was released before it committed a response, so that its replacement
// can serve the request instead.
func (h *HTTPHandler) serveAttempt(rw http.ResponseWriter, req *http.Request) (retry bool) {
	// Resolve the current handler within the resolve timeout.
	ctx := req.Context()
	var released sync.Once
	releasedCh := make(chan struct{})
	resolveCtx, resolveCancel := buildHTTPHandlerResolveContext(ctx)
	defer resolveCancel()
	access, accessRel, err := h.rc.ResolveWithReleased(resolveCtx, func() {
		released.Do(func() {
			close(releasedCh)
		})
	})

	// Return resolution failures to the requesting client.
	if err != nil {
		if resolveCtx.Err() != nil &&
			(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			err = errors.Wrap(context.Cause(resolveCtx), errHTTPHandlerResolveTimeout.Error())
		}
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		rw.WriteHeader(500)
		_, _ = rw.Write([]byte(err.Error())) //nolint:gosec // internal error, not user-controlled
		return false
	}

	// Release the handler even when it panics, as httputil.ReverseProxy does
	// to abort a response.
	defer accessRel()

	// Return not-found when no handler is currently available.
	if access == nil {
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		rw.WriteHeader(404)
		_, _ = rw.Write([]byte("404 not found"))
		return false
	}

	// Cancel the request when the handler is released.
	serveCtx, serveCancel := context.WithCancel(ctx)
	defer serveCancel()
	go func() {
		select {
		case <-serveCtx.Done():
		case <-releasedCh:
			serveCancel()
		}
	}()

	// Serve the request, keeping any response the handler committed.
	stateRw := newResponseStateWriter(rw)
	access.ServeHTTP(stateRw, req.WithContext(serveCtx))
	if ctx.Err() != nil || stateRw.Committed() {
		return false
	}
	select {
	case <-releasedCh:
		return true
	default:
		return false
	}
}

type responseStateWriter struct {
	rw        http.ResponseWriter
	committed atomic.Bool
}

func newResponseStateWriter(rw http.ResponseWriter) *responseStateWriter {
	return &responseStateWriter{rw: rw}
}

func buildHTTPHandlerResolveContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeoutCause(ctx, httpHandlerResolveTimeout, errHTTPHandlerResolveTimeout)
}

// Header returns the underlying response header map.
func (w *responseStateWriter) Header() http.Header {
	return w.rw.Header()
}

// WriteHeader marks the response committed and forwards the status code.
func (w *responseStateWriter) WriteHeader(statusCode int) {
	w.committed.Store(true)
	w.rw.WriteHeader(statusCode)
}

// Write marks the response committed and writes p to the underlying writer.
func (w *responseStateWriter) Write(p []byte) (int, error) {
	w.committed.Store(true)
	return w.rw.Write(p)
}

// Committed reports whether headers or body bytes have been written.
func (w *responseStateWriter) Committed() bool {
	return w.committed.Load()
}

// Unwrap returns the underlying http.ResponseWriter.
func (w *responseStateWriter) Unwrap() http.ResponseWriter {
	return w.rw
}

// Flush marks the response committed and flushes if supported.
func (w *responseStateWriter) Flush() {
	if f, ok := w.rw.(http.Flusher); ok {
		w.committed.Store(true)
		f.Flush()
	}
}

// Hijack marks the response committed and hijacks the connection if supported.
func (w *responseStateWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.rw.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response writer does not support hijacking")
	}
	w.committed.Store(true)
	return h.Hijack()
}

// Push initiates an HTTP/2 server push if supported.
func (w *responseStateWriter) Push(target string, opts *http.PushOptions) error {
	p, ok := w.rw.(http.Pusher)
	if !ok {
		return http.ErrNotSupported
	}
	return p.Push(target, opts)
}

// ReadFrom streams from r using io.ReaderFrom when supported.
func (w *responseStateWriter) ReadFrom(r io.Reader) (int64, error) {
	rf, ok := w.rw.(io.ReaderFrom)
	if !ok {
		w.committed.Store(true)
		return io.Copy(w.rw, r)
	}
	w.committed.Store(true)
	return rf.ReadFrom(r)
}

// _ is a type assertion
var _ http.ResponseWriter = (*responseStateWriter)(nil)

// _ is a type assertion
var _ http.Flusher = (*responseStateWriter)(nil)

// _ is a type assertion
var _ http.Hijacker = (*responseStateWriter)(nil)

// _ is a type assertion
var _ http.Pusher = (*responseStateWriter)(nil)

// _ is a type assertion
var _ io.ReaderFrom = (*responseStateWriter)(nil)

// _ is a type assertion
var _ http.Handler = (*HTTPHandler)(nil)
