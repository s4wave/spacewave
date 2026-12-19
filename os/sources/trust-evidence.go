package os_sources

import "time"

// TrustEvidence records the verified cryptographic provenance of a resolved or
// staged source. Source verification is kept strictly separate from Spacewave
// OS release authorization.
type TrustEvidence struct {
	// Provider identifies the provider whose inputs were verified.
	Provider ProviderKind
	// Verified is true only after every signature and digest gate succeeded.
	Verified bool
	// Scheme names the verification method ("ed25519", "openpgp-gpgv", "digest-pin").
	Scheme string
	// KeyIDs lists the verified signing key fingerprints in sorted order.
	KeyIDs []string
	// MetadataDigests maps signed metadata name to verified SHA-256 hex digest.
	MetadataDigests map[string]string
	// PackageDigests maps package identifier to verified archive SHA-256 hex digest.
	PackageDigests map[string]string
	// VerifiedAt records the UTC timestamp when verification completed.
	VerifiedAt time.Time
	// ReleaseAuthorized is always false during source verification so source trust
	// is never conflated with Spacewave OS release signing.
	ReleaseAuthorized bool
}
