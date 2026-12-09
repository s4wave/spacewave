//go:build !dst_assert

package dst

// Assert compiles to an empty inlineable function in default production builds
// so runtime invariant hooks add zero reads, locks, or allocations. Callers on
// hot paths that must build expensive cond or msg arguments should guard them
// with `if dst.AssertEnabled()` so Go does not evaluate arguments eagerly.
func Assert(bool, string) {}

// AssertEnabled reports whether compiled DST runtime assertions are active.
func AssertEnabled() bool {
	return false
}
