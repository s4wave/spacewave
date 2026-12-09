package packcopy

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// ErrSlowDown stops a copy immediately when the B2/S3 source returns HTTP 503
// SlowDown so the tool never hammers a throttled bucket.
var ErrSlowDown = errors.New("source throttled with 503 SlowDown")

// RateLimitedObjectStore wraps an S3/B2 ObjectStore at a fixed low request
// rate and latches on the first HTTP 503 SlowDown response, refusing all
// subsequent requests with ErrSlowDown.
type RateLimitedObjectStore struct {
	block_store_s3.ObjectStore
	// interval is the minimum spacing between consecutive requests.
	interval time.Duration
	// mtx serializes pacing timestamps.
	mtx sync.Mutex
	// lastReq is when the last request was admitted.
	lastReq time.Time
	// slowedDown latches true on the first 503 SlowDown response.
	slowedDown atomic.Bool
	// requests counts total requests forwarded to the wrapped store.
	requests atomic.Uint64
}

// NewRateLimitedObjectStore wraps objects at ratePerSec requests per second
// (zero disables pacing while keeping the stop-on-503 latch).
func NewRateLimitedObjectStore(objects block_store_s3.ObjectStore, ratePerSec float64) *RateLimitedObjectStore {
	var interval time.Duration
	if ratePerSec > 0 {
		interval = time.Duration(float64(time.Second) / ratePerSec)
	}
	return &RateLimitedObjectStore{
		ObjectStore: objects,
		interval:    interval,
	}
}

// Requests returns the number of requests sent to the wrapped store.
func (r *RateLimitedObjectStore) Requests() uint64 {
	return r.requests.Load()
}

// SlowedDown reports whether the store has latched on a 503 SlowDown.
func (r *RateLimitedObjectStore) SlowedDown() bool {
	return r.slowedDown.Load()
}

// isSlowDown reports whether err is an HTTP 503 or S3 SlowDown status error.
func isSlowDown(err error) bool {
	var se *block_store_s3.StatusError
	if !errors.As(err, &se) {
		return false
	}
	return se.StatusCode == http.StatusServiceUnavailable || se.Code == "SlowDown"
}

// admit checks the SlowDown latch and waits for the next rate-limit slot.
func (r *RateLimitedObjectStore) admit(ctx context.Context) error {
	// Refuse immediately once any request hit 503 SlowDown.
	if r.slowedDown.Load() {
		return ErrSlowDown
	}
	if r.interval <= 0 {
		r.requests.Add(1)
		return nil
	}

	// Reserve the next slot spaced by interval.
	r.mtx.Lock()
	now := time.Now()
	next := r.lastReq.Add(r.interval)
	if next.Before(now) {
		next = now
	}
	r.lastReq = next
	r.mtx.Unlock()

	// Sleep until the reserved slot if needed, then recheck the latch.
	wait := time.Until(next)
	if wait > 0 {
		//gostyle:timer deadline
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	if r.slowedDown.Load() {
		return ErrSlowDown
	}
	r.requests.Add(1)
	return nil
}

// checkErr latches on the first 503 SlowDown and wraps it with ErrSlowDown.
func (r *RateLimitedObjectStore) checkErr(err error) error {
	if err != nil && isSlowDown(err) {
		r.slowedDown.Store(true)
		return errors.Wrap(ErrSlowDown, err.Error())
	}
	return err
}

// GetObject opens the object at the configured rate, stopping on 503 SlowDown.
func (r *RateLimitedObjectStore) GetObject(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	if err := r.admit(ctx); err != nil {
		return nil, err
	}
	body, err := r.ObjectStore.GetObject(ctx, bucket, key)
	if err != nil {
		return nil, r.checkErr(err)
	}
	return body, nil
}

// GetObjectRange reads a byte range at the configured rate, stopping on 503 SlowDown.
func (r *RateLimitedObjectStore) GetObjectRange(ctx context.Context, bucket, key string, off int64, length int) ([]byte, error) {
	if err := r.admit(ctx); err != nil {
		return nil, err
	}
	data, err := r.ObjectStore.GetObjectRange(ctx, bucket, key, off, length)
	if err != nil {
		return nil, r.checkErr(err)
	}
	return data, nil
}

// ListObjects lists keys at the configured rate, stopping on 503 SlowDown.
func (r *RateLimitedObjectStore) ListObjects(ctx context.Context, bucket, prefix string, fn func(key string, size int64) error) error {
	// Admit the request, then forward and latch on 503 SlowDown.
	if err := r.admit(ctx); err != nil {
		return err
	}
	return r.checkErr(r.ObjectStore.ListObjects(ctx, bucket, prefix, fn))
}

// _ checks RateLimitedObjectStore implements ObjectStore.
var _ block_store_s3.ObjectStore = (*RateLimitedObjectStore)(nil)
