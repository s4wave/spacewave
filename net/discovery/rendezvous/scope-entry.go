package rendezvous

// ScopeEntry names the scope one matched token belongs to, without revealing
// which account or Space it is.
type ScopeEntry struct {
	// Scope is the source class of the token.
	Scope Scope
	// ID identifies the source within its scope, such as the Space's
	// SharedObject ID. It stays private: a beacon carries only its token.
	ID string
}
