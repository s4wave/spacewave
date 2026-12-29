package space_backup_restore_test

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// countingObjectStore is an in-memory ObjectStore that records exact call
// counts for every ObjectStore operation so scaling and read-only tests can
// assert O(1) ListObjects calls and zero writes or deletes.
type countingObjectStore struct {
	// listCalls counts ListObjects invocations.
	listCalls atomic.Int64
	// getCalls counts GetObject invocations.
	getCalls atomic.Int64
	// rangeCalls counts GetObjectRange invocations.
	rangeCalls atomic.Int64
	// putCalls counts PutObject invocations.
	putCalls atomic.Int64
	// deleteCalls counts DeleteObject invocations.
	deleteCalls atomic.Int64

	// mtx guards objects.
	mtx sync.Mutex
	// objects stores raw object bytes by bucket and key.
	objects map[string][]byte
}

// newCountingObjectStore constructs an empty countingObjectStore.
func newCountingObjectStore() *countingObjectStore {
	return &countingObjectStore{
		objects: make(map[string][]byte),
	}
}

// resetCounts clears all recorded operation counters.
func (s *countingObjectStore) resetCounts() {
	s.listCalls.Store(0)
	s.getCalls.Store(0)
	s.rangeCalls.Store(0)
	s.putCalls.Store(0)
	s.deleteCalls.Store(0)
}

// PutObject stores data under bucket and key.
func (s *countingObjectStore) PutObject(_ context.Context, bucket, key string, data []byte, _ string) error {
	s.putCalls.Add(1)
	s.mtx.Lock()
	s.objects[bucket+"\x00"+key] = bytes.Clone(data)
	s.mtx.Unlock()
	return nil
}

// GetObject returns a reader for the object stored under bucket and key.
func (s *countingObjectStore) GetObject(_ context.Context, bucket, key string) (io.ReadCloser, error) {
	s.getCalls.Add(1)
	s.mtx.Lock()
	data, ok := s.objects[bucket+"\x00"+key]
	s.mtx.Unlock()
	if !ok {
		return nil, block_store_s3.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// GetObjectRange returns the requested byte range of the object stored under
// bucket and key.
func (s *countingObjectStore) GetObjectRange(_ context.Context, bucket, key string, off int64, length int) ([]byte, error) {
	s.rangeCalls.Add(1)
	s.mtx.Lock()
	data, ok := s.objects[bucket+"\x00"+key]
	s.mtx.Unlock()
	if !ok {
		return nil, block_store_s3.ErrNotFound
	}
	if off < 0 || off > int64(len(data)) {
		return nil, io.EOF
	}
	end := min(off+int64(length), int64(len(data)))
	return bytes.Clone(data[off:end]), nil
}

// ListObjects visits every object key under bucket and prefix in sorted order.
func (s *countingObjectStore) ListObjects(_ context.Context, bucket, prefix string, fn func(key string, size int64) error) error {
	s.listCalls.Add(1)
	fullPrefix := bucket + "\x00" + prefix
	s.mtx.Lock()
	type entry struct {
		key  string
		size int64
	}
	var matched []entry
	for fullKey, data := range s.objects {
		if strings.HasPrefix(fullKey, fullPrefix) {
			matched = append(matched, entry{
				key:  fullKey[len(bucket)+1:],
				size: int64(len(data)),
			})
		}
	}
	s.mtx.Unlock()
	slices.SortFunc(matched, func(a, b entry) int {
		return strings.Compare(a.key, b.key)
	})
	for _, item := range matched {
		if err := fn(item.key, item.size); err != nil {
			return err
		}
	}
	return nil
}

// DeleteObject removes bucket and key and increments deleteCalls.
func (s *countingObjectStore) DeleteObject(_ context.Context, bucket, key string) error {
	s.deleteCalls.Add(1)
	s.mtx.Lock()
	delete(s.objects, bucket+"\x00"+key)
	s.mtx.Unlock()
	return nil
}

// _ is a type assertion
var _ block_store_s3.ObjectStore = (*countingObjectStore)(nil)
