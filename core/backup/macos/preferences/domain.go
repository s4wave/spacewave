package backup_macos_preferences

// Domain holds one captured macOS preference domain exported as XML1 plist.
type Domain struct {
	// Scope identifies whether the domain came from Preferences or Preferences/ByHost.
	Scope Scope
	// Domain is the canonical defaults domain identifier.
	Domain string
	// Category classifies the domain for default restore selection.
	Category Category
	// DefaultSelected reports whether restore checklists tick this domain by default.
	DefaultSelected bool
	// XML holds the normalized XML1 plist bytes from defaults export.
	XML []byte
	// SHA256 holds the lowercase hex SHA-256 digest of XML.
	SHA256 string
	// SourcePath records the backing plist path that triggered this capture.
	SourcePath string
	// SourceMtimeUnixNano records the backing plist modification time in Unix nanoseconds.
	SourceMtimeUnixNano int64
	// SourceSize records the backing plist size in bytes.
	SourceSize int64
}

// Key returns the comparable DomainKey for d.
func (d Domain) Key() DomainKey {
	return DomainKey{Scope: d.Scope, Domain: d.Domain}
}
