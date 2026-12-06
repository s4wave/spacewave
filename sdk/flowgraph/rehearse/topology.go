package flowgraph_rehearse

// Topology describes how Devices in a rehearsal are grouped into simulated LANs
// and which LANs can route to each other.
type Topology struct {
	// DeviceLAN maps Device object key to a LAN name. Devices not listed share
	// the "default" LAN.
	DeviceLAN map[string]string
	// LANLinks lists pairs of LAN names connected by a simulated router link.
	LANLinks [][2]string
}
