//go:build !race && (!js || goscript)

package kernel

// raceEnabled is true when the race detector instruments the test binary.
const raceEnabled = false
