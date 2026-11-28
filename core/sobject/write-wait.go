package sobject

// WriteWait is the error a body's writer returns while replay waits: nothing
// was written. The health's replay state says what replay waits for.
type WriteWait struct {
	// Wait is the replay wait that refused the write, or nil when unknown.
	// Its kind tells the person whether only a newer build ends the wait.
	Wait *SOReplayWait
	// Wake is closed once the body's state changes. The state change may end
	// the wait.
	Wake <-chan struct{}
}

// Error returns the error message.
func (w *WriteWait) Error() string {
	if w.Wait.GetUpgrade() != nil {
		return "the Space is read only on this device until it runs a newer build: this build cannot read an operation another device wrote"
	}
	return ErrReplayWaits.Error()
}

// Is matches ErrReplayWaits.
func (w *WriteWait) Is(target error) bool {
	return target == ErrReplayWaits
}
