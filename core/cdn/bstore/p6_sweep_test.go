package cdn_bstore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/cdn"
)

func TestGetDecodedBlockCacheConcurrentWithClose(t *testing.T) {
	store, err := NewCdnBlockStore(Options{
		SpaceID:    "space-race",
		CdnBaseURL: "https://cdn.example",
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 200 {
			_ = store.GetDecodedBlockCache()
		}
	}()
	store.Close()
	wg.Wait()
}

type cancelAwareGrants struct {
	started chan struct{}
	calls   atomic.Int64
}

func (s *cancelAwareGrants) SpaceGrant(ctx context.Context, spaceID string) (*cdn.CdnSpaceGrant, error) {
	n := s.calls.Add(1)
	if n == 1 {
		close(s.started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &cdn.CdnSpaceGrant{
		SpaceId:       spaceID,
		PackBaseUrl:   "https://bucket.example/file/b",
		Authorization: "fresh-token",
		ExpiresAtMs:   time.Now().Add(time.Hour).UnixMilli(),
	}, nil
}

func TestGrantKeeperHealthyWaiterRetriesAfterLeaderCancel(t *testing.T) {
	src := &cancelAwareGrants{started: make(chan struct{})}
	k := NewGrantKeeper(src, "space")

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leaderDone := make(chan error, 1)
	go func() {
		_, err := k.Current(leaderCtx)
		leaderDone <- err
	}()
	<-src.started

	waiterDone := make(chan *cdn.CdnSpaceGrant, 1)
	waiterErr := make(chan error, 1)
	go func() {
		g, err := k.Current(t.Context())
		if err != nil {
			waiterErr <- err
			return
		}
		waiterDone <- g
	}()

	// Wait until the waiter joins the in-flight load, then cancel only the leader.
	time.Sleep(20 * time.Millisecond)
	cancelLeader()
	<-leaderDone

	select {
	case err := <-waiterErr:
		t.Fatalf("healthy waiter failed with leader's cancellation: %v", err)
	case g := <-waiterDone:
		if g.GetAuthorization() != "fresh-token" {
			t.Fatalf("got token %q, want fresh-token", g.GetAuthorization())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for healthy waiter")
	}
}

type rotatingGrants struct {
	baseURL string
	calls   atomic.Int64
}

func (s *rotatingGrants) SpaceGrant(_ context.Context, spaceID string) (*cdn.CdnSpaceGrant, error) {
	n := s.calls.Add(1)
	tok := "old-token"
	if n > 1 {
		tok = "good-token"
	}
	return &cdn.CdnSpaceGrant{
		SpaceId:       spaceID,
		PackBaseUrl:   s.baseURL,
		Authorization: tok,
		ExpiresAtMs:   time.Now().Add(time.Hour).UnixMilli(),
	}, nil
}

func TestGrantOpenerStale401DoesNotDropRotatedGrant(t *testing.T) {
	oldStarted := make(chan struct{})
	releaseOld := make(chan struct{})
	var oldOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "old-token" {
			oldOnce.Do(func() { close(oldStarted) })
			<-releaseOld
			http.Error(w, "expired", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Range", "bytes 4-7/8")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("efgh"))
	}))
	defer srv.Close()

	src := &rotatingGrants{baseURL: srv.URL}
	k := NewGrantKeeper(src, "space")
	opener := k.Opener(srv.Client())
	pr, err := opener("pack1", 8)
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	pr.SetExactReads()

	// Start request 1 for bytes [0,4) with old-token and hold it in flight.
	req1Done := make(chan error, 1)
	go func() {
		buf := make([]byte, 4)
		_, rerr := pr.ReaderAt(t.Context()).ReadAt(buf, 0)
		req1Done <- rerr
	}()
	<-oldStarted

	// Rotate the keeper to good-token while request 1 is still in flight, and
	// run request 2 on bytes [4,8) so it starts a second HTTP request with good-token.
	k.mtx.Lock()
	k.grant = nil
	k.mtx.Unlock()
	buf := make([]byte, 4)
	if _, err := pr.ReaderAt(t.Context()).ReadAt(buf, 4); err != nil {
		t.Fatalf("request 2 with rotated grant failed: %v", err)
	}

	// Now let request 1 return 401; it must NOT invalidate good-token.
	close(releaseOld)
	<-req1Done

	g, err := k.Current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if g.GetAuthorization() != "good-token" || src.calls.Load() != 2 {
		t.Fatalf("stale 401 invalidated rotated grant: token=%q calls=%d", g.GetAuthorization(), src.calls.Load())
	}
}
