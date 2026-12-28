package lanes

// Lease is a lane a call holds until it returns it with Pool.Put.
type Lease[T comparable] struct {
	// Lane is the lane the call holds.
	Lane T
	// Capped reports whether the lease counts against the refill and
	// background cap: the call was neither urgent nor interactive.
	Capped bool
	// Probe reports whether the call took the lane as a probe while the
	// limit was zero.
	Probe bool
}
