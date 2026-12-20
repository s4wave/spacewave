package packcopy

// SlowedDown reports whether the store has latched on a 503 SlowDown.
func (r *RateLimitedObjectStore) SlowedDown() bool {
	return r.slowedDown.Load()
}
