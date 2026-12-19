package os_build

import "time"

// QEMUBootResult holds structured serial console evidence from VerifyQEMUBoot.
type QEMUBootResult struct {
	// KernelBanner is the first console line matching ExpectedKernelSubstring.
	KernelBanner string
	// SawLoginPrompt reports whether LoginPrompt was observed on the serial console.
	SawLoginPrompt bool
	// MatchedMarkers lists every ExpectedUserspaceMarkers entry found in ConsoleLog.
	MatchedMarkers []string
	// ConsoleLog holds the complete captured serial output.
	ConsoleLog string
	// Duration records wall-clock time from QEMU start until exit.
	Duration time.Duration
	// ExitedCleanly reports whether QEMU terminated with exit status 0.
	ExitedCleanly bool
}
