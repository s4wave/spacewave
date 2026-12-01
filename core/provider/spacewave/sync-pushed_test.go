package provider_spacewave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	packfile_manifest "github.com/s4wave/spacewave/core/provider/spacewave/packfile/manifest"
	"github.com/s4wave/spacewave/db/packfile"
	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
	"github.com/sirupsen/logrus"
)

// pushedTestController is a sync controller whose remote pull routine runs
// against a test catalog server that counts SyncPull requests.
type pushedTestController struct {
	*syncController
	// pulls counts SyncPull requests.
	pulls *atomic.Int32
}

// newPushedTestController starts a controller with catalogPush set as given.
// serve answers each SyncPull by its since cursor; nil fails the request.
func newPushedTestController(t *testing.T, catalogPush bool, serve func(since uint64) *packfile.PullResponse) pushedTestController {
	// Serve the catalog and count the pulls.
	t.Helper()
	pulls := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pulls.Add(1)
		since, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64)
		page := serve(since)
		if page == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(mustMarshalVT(t, page))
	}))
	t.Cleanup(srv.Close)

	// Build the controller and run its remote pull routine.
	ctx := t.Context()
	store := newSyncTestKvStore()
	mfst, err := packfile_manifest.New(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	priv, pid := generateTestKeypair(t)
	sc := &syncController{
		le:    logrus.NewEntry(logrus.New()),
		store: store,
		client: func() (*SessionClient, error) {
			return NewSessionClient(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid.String()), nil
		},
		resourceID: "space-1",
		mfst:       mfst,
		lower:      packfile_store.NewPackfileStore(nil, nil, nil),
		conf:       &SyncConfig{CatalogPush: catalogPush},
	}
	sc.remotePullRoutine = newCoalescedTriggerRoutine(sc.le, "test-bstore-remote-pull", sc.pullRemoteOnTrigger)
	runCtx, cancel := context.WithCancel(context.Background())
	sc.remotePullRoutine.SetContext(runCtx)
	t.Cleanup(func() {
		cancel()
		sc.remotePullRoutine.ClearContext()
	})
	return pushedTestController{syncController: sc, pulls: pulls}
}

// push delivers a bstore_nonce event carrying the page (since, through].
func (c pushedTestController) push(since, through uint64, entries ...*packfile.PackfileEntry) {
	c.ReceiveBlockStoreNonce(&api.BlockStoreNonceEventPayload{
		ResourceId: "space-1",
		Nonce:      through,
		Since:      since,
		Page:       &packfile.PullResponse{Entries: entries, LatestSequence: through},
	})
}

// wait waits for the pull cursor to reach seq.
func (c pushedTestController) wait(t *testing.T, seq uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := c.WaitPullSequence(ctx, seq); err != nil {
		t.Fatalf("wait for cursor %d: %v", seq, err)
	}
}

// TestSyncPushedPages checks the receiver contract for pushed catalog pages:
// contiguous pages move the cursor with no SyncPull, a stale page is dropped
// without restoring a replaced pack, a page past a gap is dropped and the
// cursor is pulled once, and a failed pull ends the wait with its error.
func TestSyncPushedPages(t *testing.T) {
	// Serve the gap's pull from cursor 3, and fail any other.
	c := newPushedTestController(t, true, func(since uint64) *packfile.PullResponse {
		if since != 3 {
			return nil
		}
		return &packfile.PullResponse{
			Entries:        []*packfile.PackfileEntry{{Id: "d", Sequence: 4}, {Id: "e", Sequence: 6}},
			LatestSequence: 6,
		}
	})

	// Contiguous pages, the second overlapping the first, apply with no pull.
	c.push(0, 2, &packfile.PackfileEntry{Id: "a", Sequence: 1}, &packfile.PackfileEntry{Id: "b", Sequence: 2})
	c.wait(t, 2)
	c.push(1, 3, &packfile.PackfileEntry{Id: "b", Sequence: 2}, &packfile.PackfileEntry{Id: "c", Sequence: 3})
	c.wait(t, 3)
	if n := c.pulls.Load(); n != 0 {
		t.Fatalf("contiguous pages issued %d pulls, want 0", n)
	}
	if c.mfst.GetEntry("c") == nil {
		t.Fatal("pushed page entry c not applied")
	}

	// A replacement at 3 retires a; a stale page that lists a is dropped.
	replace := []*packfile.PackReplacementEvent{{Sequence: 3, ReplacedPackIds: []string{"a"}}}
	if err := c.applyManifestDelta(t.Context(), nil, replace, 3); err != nil {
		t.Fatal(err)
	}
	c.push(0, 1, &packfile.PackfileEntry{Id: "a", Sequence: 1})
	c.push(0, 3, &packfile.PackfileEntry{Id: "a", Sequence: 1})
	if err := c.applyPushedPages(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c.mfst.GetEntry("a") != nil {
		t.Fatal("stale pushed page restored a replaced pack")
	}

	// A page past a gap is dropped, and the cursor is pulled once.
	c.push(5, 6, &packfile.PackfileEntry{Id: "e", Sequence: 6})
	c.wait(t, 6)
	if n := c.pulls.Load(); n != 1 {
		t.Fatalf("gap issued %d pulls, want 1", n)
	}
	if c.mfst.GetEntry("d") == nil {
		t.Fatal("gap pull did not apply d")
	}

	// A failed pull ends the wait with the error, not with the cursor reached.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := c.WaitPullSequence(ctx, 9); err == nil || ctx.Err() != nil {
		t.Fatalf("wait past a failing pull: %v", err)
	}
}

// TestSyncPushedPagesOff checks that without catalog_push a bstore_nonce event
// is a plain nonce: its page is ignored and the cursor is pulled.
func TestSyncPushedPagesOff(t *testing.T) {
	// Serve the catalog through 2 from any cursor.
	c := newPushedTestController(t, false, func(uint64) *packfile.PullResponse {
		return &packfile.PullResponse{
			Entries:        []*packfile.PackfileEntry{{Id: "pulled", Sequence: 2}},
			LatestSequence: 2,
		}
	})

	// The page is ignored and the nonce pulls.
	c.push(0, 2, &packfile.PackfileEntry{Id: "pushed", Sequence: 2})
	c.wait(t, 2)
	if n := c.pulls.Load(); n != 1 {
		t.Fatalf("nonce issued %d pulls, want 1", n)
	}
	if c.mfst.GetEntry("pushed") != nil || c.mfst.GetEntry("pulled") == nil {
		t.Fatal("catalog_push off applied the pushed page")
	}
	c.pullBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if len(c.pushed) != 0 {
			t.Fatal("catalog_push off queued the pushed page")
		}
	})
}
