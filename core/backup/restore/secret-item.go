package backup_restore

// SecretItem describes metadata for one portable secret without carrying its
// plaintext payload.
type SecretItem struct {
	// ObjectKey is the spacewave/secret World object key.
	ObjectKey string
	// DisplayName is the user-visible label of the secret.
	DisplayName string
	// Kind identifies the secret type such as ssh_private_key.
	Kind string
	// DestRelPath optionally overrides the home-relative destination path.
	DestRelPath string
}
