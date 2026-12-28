//go:build !js

package goscriptbench

import "context"

// Workload supplies setup, restart, measurement, and validation behavior to a Runner.
type Workload interface {
	// Setup prepares the benchmark workload and returns run metadata.
	Setup(ctx context.Context) (RunMetadata, error)
	// Restart resets recreated state before a benchmark sample runs.
	Restart(ctx context.Context, request SampleRequest) error
	// Measure executes one benchmark sample and records its measurements.
	Measure(ctx context.Context, request SampleRequest) (Measurement, error)
	// Validate checks that a collected sample satisfies workload invariants.
	Validate(ctx context.Context, request SampleRequest, sample Sample) error
}
