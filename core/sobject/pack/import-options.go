package pack

// ImportOptions configures zero-trust sneakernet pack import.
type ImportOptions struct {
	// ExpectedSpaceID optionally enforces that the pack matches this Space ID.
	ExpectedSpaceID string
}
