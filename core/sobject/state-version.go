package sobject

// SOStateVersion identifies one accepted state and its provider obligations in
// one mount. Providers replace it whenever either changes. It is process-local.
type SOStateVersion struct {
	// identity distinguishes commits even when their state bytes are equal.
	identity *byte
}

// NewSOStateVersion returns a distinct accepted version.
func NewSOStateVersion() SOStateVersion { return SOStateVersion{identity: new(byte)} }
