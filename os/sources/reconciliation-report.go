package os_sources

// ReconciliationReport records the explicit reconciliation actions applied to a
// staged distribution root for Spacewave OS immutable boot.
type ReconciliationReport struct {
	// Passed is true when the staged root satisfies the ImmutableRootPolicy.
	Passed bool
	// DetectedInitSystem identifies the primary init system found in the root.
	DetectedInitSystem string
	// EnsuredMountpoints lists immutable-root mountpoints present or provisioned.
	EnsuredMountpoints []string
	// WritableRedirects maps root-relative writable paths to their runtime target
	// ("tmpfs" or "/data/...").
	WritableRedirects map[string]string
	// MaskedServices lists auto-upgrade or conflicting services masked for
	// immutable image operation.
	MaskedServices []string
	// PackageDBVerified reports whether the provider's native package database
	// was found intact inside the staged root.
	PackageDBVerified bool
	// Diagnostics lists human-readable reconciliation notes or failure reasons.
	Diagnostics []string
}
