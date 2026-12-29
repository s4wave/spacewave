package backup_flowgraph

import "sync"

// SingleFlight prevents overlapping concurrent backup passes for the same
// MachineProfile key.
type SingleFlight struct {
	// mtx guards active.
	mtx sync.Mutex
	// active holds the set of profile keys currently executing a backup pass.
	active map[string]struct{}
}

// NewSingleFlight constructs an idle SingleFlight guard.
func NewSingleFlight() *SingleFlight {
	return &SingleFlight{
		active: make(map[string]struct{}),
	}
}

// TryAcquire marks key active and returns a release callback and true when no
// pass is currently running for key. Otherwise it returns (nil, false).
func (s *SingleFlight) TryAcquire(key string) (func(), bool) {
	// Check and record active membership under the mutex.
	s.mtx.Lock()
	if s.active == nil {
		s.active = make(map[string]struct{})
	}
	if _, busy := s.active[key]; busy {
		s.mtx.Unlock()
		return nil, false
	}
	s.active[key] = struct{}{}
	s.mtx.Unlock()

	// Return an idempotent release function that clears key once.
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mtx.Lock()
			delete(s.active, key)
			s.mtx.Unlock()
		})
	}, true
}
