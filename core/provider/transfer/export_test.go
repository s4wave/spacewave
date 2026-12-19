package provider_transfer

import "time"

// SetSendTimeout sets how long cleanup waits for the target's copy of a
// shared Space to receive the source's operations, and returns a restore.
func SetSendTimeout(d time.Duration) (restore func()) {
	prev := sendTimeout
	sendTimeout = d
	return func() { sendTimeout = prev }
}

// WaitOperation exports waitOperation for tests.
var WaitOperation = waitOperation
