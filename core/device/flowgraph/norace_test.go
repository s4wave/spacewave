//go:build !js && !race

package device_flowgraph

// raceEnabled reports that the race detector instruments this test binary,
// which slows it too much to hold wall-clock latency budgets.
const raceEnabled = false
