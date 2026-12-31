package duetbridge

import (
	"slices"
	"sync"
	"time"
)

// limiter allows a number of attempts in a sliding window, for each client and
// for all of them together.
type limiter struct {
	// perClient and total are the attempts allowed in one window.
	perClient, total int
	// window is the length of the window.
	window time.Duration
	// clock returns the current time.
	clock func() time.Time
	// mtx guards attempts.
	mtx sync.Mutex
	// attempts holds the allowed attempts of the last window, at most total.
	attempts []attempt
}

// attempt is one allowed attempt.
type attempt struct {
	// client names who made it.
	client string
	// at is when it was made.
	at time.Time
}

// allow records an attempt by client and reports whether it may go on. A
// refused attempt does not lengthen the wait.
func (l *limiter) allow(client string) bool {
	// Forget the attempts that left the window.
	l.mtx.Lock()
	defer l.mtx.Unlock()
	now := l.clock()
	l.attempts = slices.DeleteFunc(l.attempts, func(a attempt) bool {
		return now.Sub(a.at) >= l.window
	})

	// Count this client's attempts among the rest.
	count := 0
	for _, a := range l.attempts {
		if a.client == client {
			count++
		}
	}
	if count >= l.perClient || len(l.attempts) >= l.total {
		return false
	}
	l.attempts = append(l.attempts, attempt{client: client, at: now})
	return true
}
