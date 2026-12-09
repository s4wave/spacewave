//go:build dst_assert

package dst

// Assert panics immediately when cond is false under -tags=dst_assert so
// deterministic simulation runs fail fast at the exact invariant violation.
func Assert(cond bool, msg string) {
	if !cond {
		panic("dst invariant violation: " + msg)
	}
}

// AssertEnabled reports whether compiled DST runtime assertions are active.
func AssertEnabled() bool {
	return true
}
