package sobject_stateindex

import (
	"sync"

	"github.com/pkg/errors"
)

// ErrStagingFull is returned when a piece would raise a Staging past its
// limit.
var ErrStagingFull = errors.New("staged state exceeds its limit")

// Staging holds the descriptors, nodes and records fetched for transfers that
// have not committed, by hash. A Walk puts a piece here only after checking it
// against the hash that named it, so every piece is genuine for that hash, but
// none is trusted: the state it belongs to has not been verified. Staging
// outlives one transfer, so a transfer that resumes after a disconnect fetches
// only what is still missing. It is memory only; a restart loses it. It is
// safe for concurrent use.
type Staging struct {
	// limit bounds the total bytes held.
	limit int
	// mtx guards size and data.
	mtx sync.Mutex
	// size is the total bytes held.
	size int
	// data holds each piece by hash.
	data map[Hash][]byte
}

// NewStaging returns an empty Staging that holds at most limit bytes.
func NewStaging(limit int) *Staging {
	return &Staging{limit: limit, data: make(map[Hash][]byte)}
}

// Get returns the piece h names, if staged. The caller must not modify it.
func (s *Staging) Get(h Hash) ([]byte, bool) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	data, ok := s.data[h]
	return data, ok
}

// Room returns how many more bytes the Staging accepts.
func (s *Staging) Room() int {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.limit - s.size
}

// put holds data, already checked against h.
func (s *Staging) put(h Hash, data []byte) error {
	// Hold a piece once, and only within the limit.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if _, ok := s.data[h]; ok {
		return nil
	}
	if s.size+len(data) > s.limit {
		return ErrStagingFull
	}
	s.data[h], s.size = data, s.size+len(data)
	return nil
}

// Retain drops every piece for which keep returns false. A transfer that
// commits or is refused retains nothing of its own pieces.
func (s *Staging) Retain(keep func(Hash) bool) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	for h, data := range s.data {
		if !keep(h) {
			delete(s.data, h)
			s.size -= len(data)
		}
	}
}
