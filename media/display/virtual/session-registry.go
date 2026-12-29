package virtual

import "sync"

// SessionRegistry indexes live virtual display sessions by capability ID for
// media/display's SOURCE_SANDBOX_VIRTUAL controller without mutable package state.
type SessionRegistry struct {
	// mtx guards sessions.
	mtx sync.RWMutex
	// sessions maps capability IDs to active virtual display sessions.
	sessions map[string]*Session
}

// NewSessionRegistry constructs an empty virtual display session registry.
func NewSessionRegistry() *SessionRegistry {
	return &SessionRegistry{
		sessions: make(map[string]*Session),
	}
}

// Register binds capabilityID to sess for SOURCE_SANDBOX_VIRTUAL lookup.
func (r *SessionRegistry) Register(capabilityID string, sess *Session) {
	if r == nil || capabilityID == "" || sess == nil {
		return
	}
	r.mtx.Lock()
	r.sessions[capabilityID] = sess
	r.mtx.Unlock()
}

// Lookup returns the virtual display session bound to capabilityID.
func (r *SessionRegistry) Lookup(capabilityID string) (*Session, bool) {
	// Return early on an empty registry or blank capability ID.
	if r == nil || capabilityID == "" {
		return nil, false
	}
	r.mtx.RLock()
	sess, ok := r.sessions[capabilityID]
	r.mtx.RUnlock()
	return sess, ok
}

// Unregister removes capabilityID from the registry.
func (r *SessionRegistry) Unregister(capabilityID string) {
	if r == nil || capabilityID == "" {
		return
	}
	r.mtx.Lock()
	delete(r.sessions, capabilityID)
	r.mtx.Unlock()
}
