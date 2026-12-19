//go:build js

package oshost

// probeHostReadiness reports unavailable in browser GoScript runtimes.
func probeHostReadiness() HostReadiness {
	return HostReadiness{
		ReadinessDetail: "OS host services require a native Linux host with Bubblewrap and verified toolroots",
	}
}
