package scenario

// Expectation identifies a scenario/runtime row required by an aggregate job.
type Expectation struct {
	// Scenario names the required scenario.
	Scenario string
	// Runtime names the required runtime.
	Runtime string
}
