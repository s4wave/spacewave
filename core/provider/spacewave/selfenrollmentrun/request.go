package selfenrollmentrun

import "slices"

// Summary describes the pending shared objects for a self-enrollment run.
type Summary interface {
	// GetIDs returns the pending shared object IDs.
	GetIDs() []string
	// GetGenerationKey identifies the pending object set.
	GetGenerationKey() string
	// GetCount is the number of pending shared objects.
	GetCount() uint32
}

// Request is the durable input to a visible self-enrollment run.
type Request struct {
	// GenerationKey identifies the pending object set the run enrolls.
	GenerationKey string
	// IDs lists the shared objects the run enrolls.
	IDs []string
}

// NewRequest builds an owned request snapshot from summary.
func NewRequest(summary Summary) *Request {
	if summary == nil || summary.GetCount() == 0 {
		return nil
	}
	return &Request{
		GenerationKey: summary.GetGenerationKey(),
		IDs:           slices.Clone(summary.GetIDs()),
	}
}

// ShouldAutoStart reports whether a pending summary should schedule a run.
func ShouldAutoStart(
	summary Summary,
	skippedGenerationKey string,
	routineReady bool,
	unlockedKeys int,
) bool {
	if !routineReady || summary == nil || summary.GetCount() == 0 {
		return false
	}
	if skippedGenerationKey != "" && skippedGenerationKey == summary.GetGenerationKey() {
		return false
	}
	return unlockedKeys != 0
}
