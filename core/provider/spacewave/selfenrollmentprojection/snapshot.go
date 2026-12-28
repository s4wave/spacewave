package selfenrollmentprojection

// Snapshot carries Provider Account state needed by the self-enrollment
// projection.
type Snapshot struct {
	// Summary is the cached pending self-enrollment state.
	Summary Summary
	// Run is the visible run, or nil when none started.
	Run *RunSnapshot
	// SkippedGenerationKey names the generation the user skipped.
	SkippedGenerationKey string
	// HasCredentialStore reports whether the account holds the credential store.
	HasCredentialStore bool
	// UnlockedCredentialCount is the number of unlocked account credentials.
	UnlockedCredentialCount int
}
