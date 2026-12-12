package auth_method_password

import "sync/atomic"

// loweredScryptN is the scrypt N (log2 cost) a test lowered the username and
// password derivations to, or zero outside such a test.
var loweredScryptN atomic.Uint32

// TestCleanup is the part of testing.TB that LowerScryptCostForTest needs.
type TestCleanup interface {
	// Cleanup registers a function to run when the test ends.
	Cleanup(f func())
}

// LowerScryptCostForTest makes the username and password derivations of this
// process use scrypt N = 2^n, below DefaultScryptN, until the test ends. A
// test of a login flow calls it to skip the seconds and 1GiB each derivation
// costs. The keys it derives match no real account, and only a test, which
// has a TestCleanup, can call it.
func LowerScryptCostForTest(tb TestCleanup, n uint32) {
	// Refuse a cost that is not a reduction.
	if n == 0 || n >= DefaultScryptN {
		panic("auth_method_password: test scrypt cost must be within [1, DefaultScryptN)")
	}

	// Lower the cost and restore the default when the test ends.
	loweredScryptN.Store(n)
	tb.Cleanup(func() { loweredScryptN.Store(0) })
}

// scryptCostN returns the scrypt N (log2 cost) the username and password
// derivations use: DefaultScryptN outside a test that lowered it.
func scryptCostN() uint32 {
	if n := loweredScryptN.Load(); n != 0 {
		return n
	}
	return DefaultScryptN
}
