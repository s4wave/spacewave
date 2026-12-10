//go:build !js && !wasip1

package volume_s4db

import (
	"context"
	stderrors "errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/s4db"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// DefaultReadOnlyCacheBytes bounds each pooled read-only s4db handle's block cache.
const DefaultReadOnlyCacheBytes = 16 * 1024 * 1024

// ErrFallbackToSRPC reports that a local read-only s4db open cannot serve the
// requested file (for example, slot exhaustion, format upgrade needed, inode
// mismatch, or missing permissions) and callers should fall back to SRPC.
var ErrFallbackToSRPC = stderrors.New("local s4db read-only unavailable; fall back to SRPC")

// pooledVolume holds one shared read-only Volume handle inside a ReadOnlyPool.
type pooledVolume struct {
	id  VolumeIdentity
	vol *Volume
	db  *s4db.DB
}

// ReadOnlyPool shares one read-only s4db Volume handle per canonical path inside
// a process, respecting s4db's once-per-process descriptor rule while scoping
// every block and key read tightly so reader pins never outlive the call.
type ReadOnlyPool struct {
	// le logs read-only open and fallback transitions.
	le *logrus.Entry
	// cacheBytes configures each opened s4db handle's block cache size.
	cacheBytes int
	// mtx guards handles, retired, and closed.
	mtx sync.RWMutex
	// active tracks in-flight ReadBlock/ReadKey/ScanPrefix calls so Close waits cleanly.
	active sync.WaitGroup
	// handles maps canonical Volume path -> open read-only Volume entry.
	handles map[string]*pooledVolume
	// retired holds superseded entries closed only once Close waits for active readers.
	retired []*pooledVolume
	// closed rejects new opens once Close starts.
	closed bool
}

// NewReadOnlyPool constructs a ReadOnlyPool with cacheBytes per opened Volume.
func NewReadOnlyPool(le *logrus.Entry, cacheBytes int) *ReadOnlyPool {
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}
	if cacheBytes <= 0 {
		cacheBytes = DefaultReadOnlyCacheBytes
	}
	return &ReadOnlyPool{
		le:         le,
		cacheBytes: cacheBytes,
		handles:    make(map[string]*pooledVolume),
	}
}

// OpenVolume returns the shared read-only Volume for id, verifying filesystem
// identity before opening. Conditions that require SRPC fallback wrap
// ErrFallbackToSRPC.
func (p *ReadOnlyPool) OpenVolume(ctx context.Context, id VolumeIdentity) (*Volume, error) {
	// Reject empty paths and probe the read-locked cache first without syscalls.
	if id.Path == "" {
		return nil, ErrFallbackToSRPC
	}
	p.mtx.RLock()
	if p.closed {
		p.mtx.RUnlock()
		return nil, ErrFallbackToSRPC
	}
	if cached, ok := p.handles[id.Path]; ok && cached.vol != nil && cached.id.MatchesIdentity(id) {
		vol := cached.vol
		p.mtx.RUnlock()
		return vol, nil
	}
	p.mtx.RUnlock()

	// Canonicalize on cache miss before taking the write lock.
	canonical, err := canonicalVolumePath(id.Path)
	if err != nil {
		return nil, stderrors.Join(ErrFallbackToSRPC, err)
	}
	id.Path = canonical

	// Upgrade to the write lock and verify inode identity before opening s4db.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if p.closed {
		return nil, ErrFallbackToSRPC
	}
	if cached, ok := p.handles[canonical]; ok {
		if cached.vol != nil && cached.id.MatchesIdentity(id) {
			return cached.vol, nil
		}
		if cached.db != nil && cached.vol == nil && cached.id.MatchesIdentity(id) {
			return nil, ErrFallbackToSRPC
		}
		p.retired = append(p.retired, cached)
		delete(p.handles, canonical)
	}

	// Confirm the on-disk file matches the daemon's advertised device and inode.
	actual, err := StatVolumeIdentity(id.VolumeID, canonical)
	if err != nil {
		return nil, classifyReadOnlyFallback(err)
	}
	if !actual.MatchesIdentity(id) {
		return nil, stderrors.Join(ErrFallbackToSRPC, errors.New("volume inode mismatch"))
	}

	// Open the Volume strictly read-only and share its underlying s4db.DB handle.
	vol, err := NewVolume(ctx, p.le, &Config{
		Path:       canonical,
		ReadOnly:   true,
		CacheBytes: int64(p.cacheBytes),
	})
	if err != nil {
		return nil, classifyReadOnlyFallback(err)
	}
	p.handles[canonical] = &pooledVolume{id: actual, vol: vol, db: GetDB(vol)}
	return vol, nil
}

// OpenRawDB opens or reuses a read-only s4db.DB handle directly for key/prefix
// inspection when a caller holds no Volume wrapper, wrapping fallback reasons
// with ErrFallbackToSRPC.
func (p *ReadOnlyPool) OpenRawDB(id VolumeIdentity) (*s4db.DB, error) {
	// Reject empty paths and probe the read-locked cache first without syscalls.
	if id.Path == "" {
		return nil, ErrFallbackToSRPC
	}
	p.mtx.RLock()
	if p.closed {
		p.mtx.RUnlock()
		return nil, ErrFallbackToSRPC
	}
	if cached, ok := p.handles[id.Path]; ok && cached.db != nil && cached.id.MatchesIdentity(id) {
		db := cached.db
		p.mtx.RUnlock()
		return db, nil
	}
	p.mtx.RUnlock()

	// Canonicalize on cache miss before taking the write lock.
	canonical, err := canonicalVolumePath(id.Path)
	if err != nil {
		return nil, stderrors.Join(ErrFallbackToSRPC, err)
	}
	id.Path = canonical

	// Upgrade to the write lock and discard any stale handle for this path.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if p.closed {
		return nil, ErrFallbackToSRPC
	}
	if cached, ok := p.handles[canonical]; ok {
		if cached.db != nil && cached.id.MatchesIdentity(id) {
			return cached.db, nil
		}
		p.retired = append(p.retired, cached)
		delete(p.handles, canonical)
	}

	// Verify on-disk device and inode identity before opening s4db.
	actual, err := StatVolumeIdentity(id.VolumeID, canonical)
	if err != nil {
		return nil, classifyReadOnlyFallback(err)
	}
	if !actual.MatchesIdentity(id) {
		return nil, stderrors.Join(ErrFallbackToSRPC, errors.New("s4db inode mismatch"))
	}

	// Open one read-only s4db handle and retain it in the pool.
	db, err := s4db.Open(canonical, s4db.Options{
		ReadOnly:   true,
		CacheBytes: p.cacheBytes,
	})
	if err != nil {
		return nil, classifyReadOnlyFallback(err)
	}
	p.handles[canonical] = &pooledVolume{id: actual, db: db}
	return db, nil
}

// enterRead pins the pool against Close for the duration of one read call.
func (p *ReadOnlyPool) enterRead() bool {
	// Acquire the read lock and register an active reader if the pool is still open.
	p.mtx.RLock()
	if p.closed {
		p.mtx.RUnlock()
		return false
	}
	p.active.Add(1)
	p.mtx.RUnlock()
	return true
}

// ReadBlock reads one content-addressed block directly from id's local s4db
// Volume, releasing its reader snapshot before returning.
func (p *ReadOnlyPool) ReadBlock(
	ctx context.Context,
	id VolumeIdentity,
	ref *block.BlockRef,
) ([]byte, bool, error) {
	// Pin the pool against concurrent Close while reading the block.
	if !p.enterRead() {
		return nil, false, ErrFallbackToSRPC
	}
	defer p.active.Done()

	// Acquire the pooled read-only Volume and perform one short-lived block read.
	vol, err := p.OpenVolume(ctx, id)
	if err != nil {
		return nil, false, err
	}
	return vol.GetBlock(ctx, ref)
}

// ReadKey reads a single key from a raw read-only s4db file and discards the
// snapshot immediately so no reader pin outlives the call.
func (p *ReadOnlyPool) ReadKey(
	ctx context.Context,
	id VolumeIdentity,
	key []byte,
) ([]byte, bool, error) {
	// Pin the pool against concurrent Close while executing the read transaction.
	if !p.enterRead() {
		return nil, false, ErrFallbackToSRPC
	}
	defer p.active.Done()

	// Open or reuse the read-only handle and start a short-lived read transaction.
	db, err := p.OpenRawDB(id)
	if err != nil {
		return nil, false, err
	}
	tx, err := db.NewTransaction(ctx, false)
	if err != nil {
		return nil, false, classifyReadOnlyFallback(err)
	}
	defer tx.Discard()

	// Look up the key; s4db Tx.Get already returns a caller-owned slice.
	val, found, err := tx.Get(ctx, key)
	if err != nil || !found {
		return nil, false, err
	}
	return val, true, nil
}

// ScanPrefix streams every key/value pair matching prefix from a read-only s4db
// file without collecting the full range in memory, discarding its snapshot on return.
func (p *ReadOnlyPool) ScanPrefix(
	ctx context.Context,
	id VolumeIdentity,
	prefix []byte,
	yield func(key, value []byte) error,
) error {
	// Pin the pool against concurrent Close while streaming matching pairs.
	if !p.enterRead() {
		return ErrFallbackToSRPC
	}
	defer p.active.Done()

	// Open or reuse the read-only handle and stream matching pairs in one snapshot.
	db, err := p.OpenRawDB(id)
	if err != nil {
		return err
	}
	tx, err := db.NewTransaction(ctx, false)
	if err != nil {
		return classifyReadOnlyFallback(err)
	}
	defer tx.Discard()
	return tx.ScanPrefix(ctx, prefix, yield)
}

// Close waits for in-flight reads to finish, then closes every pooled read-only
// handle and releases its OS reader slot.
func (p *ReadOnlyPool) Close() error {
	// Mark closed and detach all cached and retired handles under the write lock.
	p.mtx.Lock()
	if p.closed {
		p.mtx.Unlock()
		return nil
	}
	p.closed = true
	entries := make([]*pooledVolume, 0, len(p.handles)+len(p.retired))
	for k, v := range p.handles {
		entries = append(entries, v)
		delete(p.handles, k)
	}
	entries = append(entries, p.retired...)
	p.retired = nil
	p.mtx.Unlock()

	// Wait for every in-flight ReadBlock/ReadKey/ScanPrefix to finish before closing.
	p.active.Wait()

	// Close each Volume or raw DB handle once and join any close errors.
	var closeErr error
	for _, entry := range entries {
		closeErr = stderrors.Join(closeErr, closePooledVolume(entry))
	}
	return closeErr
}

// closePooledVolume closes entry once without double-closing a Volume's backing DB.
func closePooledVolume(entry *pooledVolume) error {
	if entry == nil {
		return nil
	}
	if entry.vol != nil {
		return entry.vol.Close()
	}
	if entry.db != nil {
		return entry.db.Close()
	}
	return nil
}

// canonicalVolumePath resolves path to an absolute, symlink-evaluated path.
func canonicalVolumePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// isFallbackCondition reports whether err should silently fall back to SRPC.
func isFallbackCondition(err error) bool {
	// Check each expected condition that precludes direct read-only mmap access.
	conditions := [...]error{
		volume.ErrReadOnlyUpgrade,
		s4db.ErrSlotsFull,
		s4db.ErrOpenInProcess,
		s4db.ErrNotDatabase,
		s4db.ErrUnsupported,
		os.ErrNotExist,
		os.ErrPermission,
	}
	for _, target := range conditions {
		if stderrors.Is(err, target) {
			return true
		}
	}
	return false
}

// classifyReadOnlyFallback wraps expected fallback conditions with ErrFallbackToSRPC.
func classifyReadOnlyFallback(err error) error {
	if err == nil {
		return nil
	}
	if isFallbackCondition(err) {
		return stderrors.Join(ErrFallbackToSRPC, err)
	}
	return err
}
