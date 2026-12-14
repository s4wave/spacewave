package reqsig

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
)

// testResponse returns a response with status, carrying code as a cloud
// error when code is set.
func testResponse(status int, code string) *http.Response {
	rec := httptest.NewRecorder()
	if code != "" {
		data, _ := (&api.ErrorResponse{Code: code}).MarshalJSON()
		rec.Header().Set("Content-Type", "application/json")
		rec.WriteHeader(status)
		_, _ = rec.Write(data)
		return rec.Result()
	}
	rec.WriteHeader(status)
	return rec.Result()
}

// TestDoWithKeyUploadUploadsAfterSharedUploadMisses checks that a request
// whose upload was skipped for a shared upload, which did not reach its
// server, uploads itself and succeeds, within three sends.
func TestDoWithKeyUploadUploadsAfterSharedUploadMisses(t *testing.T) {
	var u KeyUploader
	sends, uploads := 0, 0
	send := func() (*http.Response, error) {
		sends++
		switch sends {
		case 1:
			// Another request's upload, to another server, completes meanwhile.
			if _, err := u.Upload(t.Context(), u.Generation(), func(context.Context) error { return nil }); err != nil {
				t.Fatal(err)
			}
			return testResponse(http.StatusUnauthorized, CodePeerKeyRequired), nil
		case 2:
			return testResponse(http.StatusUnauthorized, CodePeerKeyRequired), nil
		default:
			if uploads == 0 {
				return testResponse(http.StatusUnauthorized, CodePeerKeyRequired), nil
			}
			return testResponse(http.StatusOK, ""), nil
		}
	}
	upload := func(context.Context) error {
		uploads++
		return nil
	}
	resp, err := DoWithKeyUpload(t.Context(), &u, send, upload)
	if err != nil {
		t.Fatalf("DoWithKeyUpload: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || sends != 3 || uploads != 1 {
		t.Fatalf("status, sends, uploads = %d, %d, %d; want 200, 3, 1", resp.StatusCode, sends, uploads)
	}
}

// TestDoWithKeyUploadWithoutUploadMapsMiss checks that a signer that cannot
// upload, such as a callback signer, gets ErrPeerKeyRequired rather than the
// 401, while any other 401 is returned with its body.
func TestDoWithKeyUploadWithoutUploadMapsMiss(t *testing.T) {
	code := CodePeerKeyRequired
	send := func() (*http.Response, error) { return testResponse(http.StatusUnauthorized, code), nil }
	if _, err := DoWithKeyUpload(t.Context(), nil, send, nil); !errors.Is(err, ErrPeerKeyRequired) {
		t.Fatalf("miss without upload: err = %v", err)
	}
	code = "invalid_signature"
	resp, err := DoWithKeyUpload(t.Context(), nil, send, nil)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("other 401: resp, err = %v, %v", resp, err)
	}
	_ = resp.Body.Close()
}

// TestKeyUploaderCancelledHolderReleases checks that an upload cancelled
// with its caller's context frees the KeyUploader, and that a waiting
// caller then runs its own upload rather than sharing the failed one.
func TestKeyUploaderCancelledHolderReleases(t *testing.T) {
	var u KeyUploader
	gen := u.Generation()
	holderCtx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	holderDone := make(chan error, 1)
	go func() {
		_, err := u.Upload(holderCtx, gen, func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return context.Cause(ctx)
		})
		holderDone <- err
	}()
	<-started

	// A waiter queues behind the holder, which is then cancelled.
	waiterDone := make(chan bool, 1)
	go func() {
		ran, err := u.Upload(t.Context(), gen, func(context.Context) error { return nil })
		if err != nil {
			t.Error(err)
		}
		waiterDone <- ran
	}()
	cancel()
	if err := <-holderDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("holder: err = %v", err)
	}
	if ran := <-waiterDone; !ran {
		t.Fatal("waiter shared the cancelled upload")
	}
	if u.Generation() != 1 {
		t.Fatalf("generation = %d, want 1", u.Generation())
	}
}

// TestKeyUploaderSharesUnauthorizedRefusal checks that requests waiting on
// an upload refused with 401 each get the refusal, with its body, rather
// than uploading again, and that a request sent after the refusal uploads
// afresh, as it must once the Session registers again.
func TestKeyUploaderSharesUnauthorizedRefusal(t *testing.T) {
	// The server refuses uploads with unknown_session until registered is set.
	var uploads atomic.Int32
	var registered atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		uploads.Add(1)
		if registered.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		data, _ := (&api.ErrorResponse{Code: "unknown_session"}).MarshalJSON()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write(data)
	}))
	defer srv.Close()
	priv, _, _ := newTestBundleKey(t)
	upload := KeyBundleUploadFunc(srv.Client(), srv.URL, priv, func(*http.Request, []byte) error { return nil })

	// Every request misses before any upload runs.
	const requests = 5
	var u KeyUploader
	var sent sync.WaitGroup
	sent.Add(requests)
	send := func() (*http.Response, error) {
		sent.Done()
		sent.Wait()
		return testResponse(http.StatusUnauthorized, CodePeerKeyRequired), nil
	}
	var done sync.WaitGroup
	for range requests {
		done.Go(func() {
			resp, err := DoWithKeyUpload(t.Context(), &u, send, upload)
			if err != nil {
				t.Errorf("DoWithKeyUpload: %v", err)
				return
			}
			data, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(data), "unknown_session") {
				t.Errorf("refusal: status %d, body %q, err %v", resp.StatusCode, data, err)
			}
		})
	}
	done.Wait()
	if n := uploads.Load(); n != 1 {
		t.Fatalf("uploads = %d, want 1", n)
	}

	// A request sent after the refusal uploads again and succeeds.
	registered.Store(true)
	sends := 0
	resp, err := DoWithKeyUpload(t.Context(), &u, func() (*http.Response, error) {
		sends++
		if sends == 1 {
			return testResponse(http.StatusUnauthorized, CodePeerKeyRequired), nil
		}
		return testResponse(http.StatusOK, ""), nil
	}, upload)
	if err != nil {
		t.Fatalf("after refusal: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || uploads.Load() != 2 {
		t.Fatalf("after refusal: status %d, uploads %d; want 200, 2", resp.StatusCode, uploads.Load())
	}
}
