package cdn_grant_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cdn_grant "github.com/s4wave/spacewave/core/cdn/hosting/grant"
)

func TestB2AuthorizeDeduplicatesConcurrentRenewalsAndHonorsCancel(t *testing.T) {
	var authCalls atomic.Int64
	gate := make(chan struct{})
	started := make(chan struct{})
	var startOnce sync.Once

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/b2api/v3/b2_authorize_account":
			n := authCalls.Add(1)
			if n == 1 {
				startOnce.Do(func() { close(started) })
				<-gate
			}
			writeJSON(w, `{"authorizationToken":"tok-`+strconv.FormatInt(n, 10)+`","apiInfo":{"storageApi":{"apiUrl":`+strconv.Quote(srvURL)+`,"downloadUrl":`+strconv.Quote(srvURL)+`}}}`)
		case "/b2api/v3/b2_get_download_authorization":
			writeJSON(w, `{"authorizationToken":"dl-token"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	b2, err := cdn_grant.NewB2(cdn_grant.B2Config{
		KeyID:          b2Key,
		ApplicationKey: b2Secret,
		BucketID:       b2BucketID,
		BucketName:     "bucket",
		APIURL:         srv.URL,
		HttpClient:     srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start leader authorization and block inside HTTP I/O.
	leaderErr := make(chan error, 1)
	go func() {
		_, err := b2.AuthorizeDownloads(t.Context(), "p/", time.Minute)
		leaderErr <- err
	}()
	<-started

	// A second caller with a short timeout must return while the leader is
	// still blocked at gate instead of stalling behind b.mtx held across I/O.
	cancelCtx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	canceledDone := make(chan error, 1)
	go func() {
		_, cerr := b2.AuthorizeDownloads(cancelCtx, "p/", time.Minute)
		canceledDone <- cerr
	}()
	select {
	case err = <-canceledDone:
		if err == nil {
			t.Fatal("expected canceled caller to fail")
		}
	case <-time.After(time.Second):
		close(gate)
		t.Fatal("canceled caller blocked behind authorize network I/O")
	}

	// A third healthy caller joins the single in-flight renewal.
	waiterErr := make(chan error, 1)
	go func() {
		_, err := b2.AuthorizeDownloads(t.Context(), "p/", time.Minute)
		waiterErr <- err
	}()
	time.Sleep(20 * time.Millisecond)
	close(gate)

	if err := <-leaderErr; err != nil {
		t.Fatalf("leader failed: %v", err)
	}
	if err := <-waiterErr; err != nil {
		t.Fatalf("waiter failed: %v", err)
	}
	if got := authCalls.Load(); got != 1 {
		t.Fatalf("expected 1 b2_authorize_account call, got %d", got)
	}
}
