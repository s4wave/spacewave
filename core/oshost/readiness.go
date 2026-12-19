package oshost

import (
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// HostReadiness summarizes whether the local host satisfies the Linux
// Bubblewrap runtime and verified toolroot requirements to serve OS services.
type HostReadiness struct {
	// BwrapAvailable reports whether Linux Bubblewrap is executable on this host.
	BwrapAvailable bool
	// AuthoringReady reports whether SPACEWAVE_KCONFIG_TOOL_ROOT is valid.
	AuthoringReady bool
	// SourcesReady reports whether SPACEWAVE_OS_SOURCES_TOOL_ROOT (or build fallback) is valid.
	SourcesReady bool
	// BuildReady reports whether SPACEWAVE_OS_BUILD_TOOL_ROOT and digest are valid.
	BuildReady bool
	// ReadinessDetail explains any missing runtime or toolroot requirement.
	ReadinessDetail string
}

// Ready reports whether Bubblewrap and all three OS service toolroots are ready.
func (r HostReadiness) Ready() bool {
	// Require Bubblewrap isolation and each OS service toolroot before advertising readiness.
	if !r.BwrapAvailable || !r.AuthoringReady {
		return false
	}
	return r.SourcesReady && r.BuildReady
}

// ToProto converts r into a DeviceOSHostCapability bound to spaceID.
func (r HostReadiness) ToProto(spaceID string) *s4wave_device.DeviceOSHostCapability {
	return &s4wave_device.DeviceOSHostCapability{
		SpaceId:         spaceID,
		Services:        s4wave_device.AllowedOSServiceIDs(),
		AuthoringReady:  r.AuthoringReady,
		SourcesReady:    r.SourcesReady,
		BuildReady:      r.BuildReady,
		BwrapAvailable:  r.BwrapAvailable,
		ReadinessDetail: r.ReadinessDetail,
	}
}

// CurrentReadiness returns the current local host OS service readiness.
func CurrentReadiness() HostReadiness {
	return probeHostReadiness()
}
