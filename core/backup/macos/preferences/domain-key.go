package backup_macos_preferences

// DomainKey uniquely identifies one captured preference domain by scope and domain name.
type DomainKey struct {
	// Scope selects portable or ByHost defaults storage.
	Scope Scope
	// Domain is the canonical defaults domain name (such as com.example.app or NSGlobalDomain).
	Domain string
}
