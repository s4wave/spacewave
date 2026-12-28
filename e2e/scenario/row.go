package scenario

// Row is the report record for one scenario/runtime pair.
type Row struct {
	// Scenario names the scenario.
	Scenario string
	// Runtime names the runtime.
	Runtime string
	// Status records the scenario outcome.
	Status Status
	// Reason explains skip, failure, or unselected outcomes.
	Reason string
}
