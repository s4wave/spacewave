package space_backup_browse

// SecretSummary describes a Secret World object without exposing its value.
type SecretSummary struct {
	// ObjectKey is the World object key of the Secret.
	ObjectKey string
	// Sealed reports whether the snapshot includes the sealed secret payload.
	Sealed bool
	// Skipped reports whether the secret was skipped during backup.
	Skipped bool
	// SkipReason explains why the secret was skipped when Skipped is true.
	SkipReason string
	// PayloadBytes is the byte length of the sealed secret value when Sealed is true.
	PayloadBytes int
}
