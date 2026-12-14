package reqsig

import (
	"context"
	"net/http"
	"net/http/httptest"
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
