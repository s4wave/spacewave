package bifrost_http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/testbed"
	"github.com/sirupsen/logrus"
)

func TestHTTPHandler(t *testing.T) {
	// Start a testbed with a bus-mounted HTTP handler.
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)
	tb, err := testbed.NewTestbed(ctx, le, testbed.TestbedOpts{
		NoEcho: true,
		NoPeer: true,
	})
	if err != nil {
		t.Fatal(err.Error())
	}
	defer startMockHandler(t, tb)()

	// Build the HTTP handler from the testbed bus.
	busHandler := NewBusHandler(tb.Bus, "test-client", true)
	handler := NewHTTPHandler(ctx, NewHTTPHandlerBuilder(busHandler))

	// perform a request
	checkMockRequest(t, handler)
}

func TestHTTPHandlerRebindsBeforeCommit(t *testing.T) {
	// Build a handler that releases its first binding before writing a response.
	ctx := context.Background()
	var resolveCount atomic.Int32
	var replacementServed atomic.Int32
	handler := NewHTTPHandler(ctx, func(ctx context.Context, released func()) (http.Handler, func(), error) {
		switch resolveCount.Add(1) {
		case 1:
			return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				released()
				<-req.Context().Done()
			}), func() {}, nil
		default:
			return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				replacementServed.Add(1)
				rw.WriteHeader(200)
				_, _ = rw.Write([]byte("replacement"))
			}), func() {}, nil
		}
	})

	// Serve the request after releasing the initial handler binding.
	req := httptest.NewRequest("GET", "/foo/bar", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// Verify the response status, body, and replacement handler invocation count.
	resp := w.Result()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 status but got %v: %s", resp.StatusCode, resp.Status)
	}
	body := w.Body.String()
	if body != "replacement" {
		t.Fatalf("expected replacement body, got %q", body)
	}
	if replacementServed.Load() != 1 {
		t.Fatalf("expected replacement handler to serve once, got %d", replacementServed.Load())
	}
}

func TestHTTPHandlerDoesNotReplayAfterCommit(t *testing.T) {
	// Build a handler that releases its binding after committing a response.
	ctx := context.Background()
	var resolveCount atomic.Int32
	var replacementServed atomic.Int32
	handler := NewHTTPHandler(ctx, func(ctx context.Context, released func()) (http.Handler, func(), error) {
		switch resolveCount.Add(1) {
		case 1:
			return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				rw.WriteHeader(200)
				_, _ = rw.Write([]byte("first"))
				released()
			}), func() {}, nil
		default:
			return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				replacementServed.Add(1)
				rw.WriteHeader(200)
				_, _ = rw.Write([]byte("replacement"))
			}), func() {}, nil
		}
	})

	// Serve the request through the handler that commits its first response.
	req := httptest.NewRequest("GET", "/foo/bar", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// Verify the response status, body, and replacement handler invocation count.
	resp := w.Result()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 status but got %v: %s", resp.StatusCode, resp.Status)
	}
	body := w.Body.String()
	if body != "first" {
		t.Fatalf("expected first body, got %q", body)
	}
	if replacementServed.Load() != 0 {
		t.Fatalf("expected replacement handler to not serve, got %d", replacementServed.Load())
	}
}

func TestHTTPHandlerTimesOutWaitingForReplacement(t *testing.T) {
	// Build a handler whose replacement waits for request cancellation.
	ctx := context.Background()
	var resolveCount atomic.Int32
	handler := NewHTTPHandler(ctx, func(ctx context.Context, released func()) (http.Handler, func(), error) {
		switch resolveCount.Add(1) {
		case 1:
			return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				released()
				<-req.Context().Done()
			}), func() {}, nil
		default:
			<-ctx.Done()
			return nil, nil, ctx.Err()
		}
	})

	// Serve the request with a deadline while the replacement remains unresolved.
	reqCtx, reqCancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer reqCancel()
	req := httptest.NewRequest("GET", "/foo/bar", nil).WithContext(reqCtx)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// Verify the HTTP response reports the replacement resolution timeout.
	resp := w.Result()
	if resp.StatusCode != 500 {
		t.Fatalf("expected 500 status but got %v: %s", resp.StatusCode, resp.Status)
	}
	body := w.Body.String()
	if !strings.Contains(body, errHTTPHandlerResolveTimeout.Error()) {
		t.Fatalf("expected timeout error body, got %q", body)
	}
}

// TestHTTPHandlerErrorResponsesPreventMIMESniffing verifies that 500 and 404
// responses emitted by HTTPHandler declare text/plain and nosniff so browsers
// cannot sniff error text as HTML.
func TestHTTPHandlerErrorResponsesPreventMIMESniffing(t *testing.T) {
	// Verify a 500 resolution error sets plain-text and nosniff headers.
	errHandler := NewHTTPHandler(t.Context(), func(context.Context, func()) (http.Handler, func(), error) {
		return nil, nil, errors.New("<script>alert(1)</script>")
	})
	errRec := httptest.NewRecorder()
	errHandler.ServeHTTP(errRec, httptest.NewRequest("GET", "/err", nil))
	if errRec.Code != 500 {
		t.Fatalf("status = %d, want 500", errRec.Code)
	}
	if got := errRec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("500 Content-Type = %q, want text/plain; charset=utf-8", got)
	}
	if got := errRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("500 X-Content-Type-Options = %q, want nosniff", got)
	}

	// Verify a 404 missing-handler response sets plain-text and nosniff headers.
	nilHandler := NewHTTPHandler(t.Context(), func(context.Context, func()) (http.Handler, func(), error) {
		return nil, func() {}, nil
	})
	nilRec := httptest.NewRecorder()
	nilHandler.ServeHTTP(nilRec, httptest.NewRequest("GET", "/missing", nil))
	if nilRec.Code != 404 {
		t.Fatalf("status = %d, want 404", nilRec.Code)
	}
	if got := nilRec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("404 Content-Type = %q, want text/plain; charset=utf-8", got)
	}
	if got := nilRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("404 X-Content-Type-Options = %q, want nosniff", got)
	}
}
