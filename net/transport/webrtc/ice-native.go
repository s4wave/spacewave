//go:build !js

package webrtc

import (
	"strings"

	"github.com/pion/dtls/v3"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/cpu"
)

// hasHardwareAES reports whether this CPU has hardware AES-GCM acceleration.
// CPUs without AES-NI or ARMv8 crypto extensions (such as 32-bit ARMv7 and
// Raspberry Pi 3/4 Cortex-A53/A72) run ChaCha20-Poly1305 much faster than
// software AES-GCM.
func hasHardwareAES() bool {
	x86AES := cpu.X86.HasAES && cpu.X86.HasPCLMULQDQ
	arm64AES := cpu.ARM64.HasAES && cpu.ARM64.HasPMULL
	return x86AES || arm64AES
}

// skipInterfacePrefixes lists the container and bridge interfaces native
// gathering skips by default.
var skipInterfacePrefixes = []string{"docker", "veth", "br-"}

// keepInterface reports whether native gathering uses the named interface by
// default.
func keepInterface(name string) bool {
	for _, prefix := range skipInterfacePrefixes {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

// applyICEOptions applies the pion-native ICE settings to the setting engine.
//
// The pion/ice network stack and consent timeouts only exist on the native
// build. The js build drives ICE through the browser RTCPeerConnection, where
// these setting-engine methods are absent, so applyICEOptions is a no-op there.
func applyICEOptions(se *webrtc.SettingEngine, o *options, conf *Config) {
	// Skip interfaces that cannot reach another machine unless told otherwise.
	if !conf.GetGatherAllInterfaces() {
		se.SetInterfaceFilter(keepInterface)
	}

	// Prefer ChaCha20-Poly1305 on CPUs without hardware AES-GCM acceleration.
	if !hasHardwareAES() {
		se.SetDTLSCipherSuites(
			dtls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
			dtls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		)
	}

	// Apply the test seams.
	if o.iceNet != nil {
		se.SetNet(o.iceNet)
	}
	if o.iceDisconnectedTimeout != 0 || o.iceFailedTimeout != 0 || o.iceKeepaliveInterval != 0 {
		se.SetICETimeouts(o.iceDisconnectedTimeout, o.iceFailedTimeout, o.iceKeepaliveInterval)
	}
}
