package world

// OperationRejection reports a deterministic application rejection. The World
// transaction owner discards all changes. Callers may present Message directly.
type OperationRejection struct {
	// Code is the stable machine-readable rejection code.
	Code string
	// Message is the safe human-readable explanation callers may present.
	Message string
}

// Error returns the safe application explanation.
func (e *OperationRejection) Error() string { return e.Message }
