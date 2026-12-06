package flowgraph_rehearse

// RouteCheck records the rehearsal result of one Flowgraph connection between
// two Device-placed standing nodes.
type RouteCheck struct {
	// ConnectionID is the Flowgraph connection ID checked.
	ConnectionID string
	// FromDevice is the output node's Device object key.
	FromDevice string
	// ToDevice is the input node's Device object key.
	ToDevice string
	// Reachable is true when the simulated peers established connectivity.
	Reachable bool
	// Error describes why connectivity failed, empty when Reachable is true.
	Error string
}
