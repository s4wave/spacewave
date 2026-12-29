package gocompiler

import (
	"github.com/aperturerobotics/util/enabled"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
)

// DefaultTinyGoEnabled reports whether TinyGo is selected by default for a
// build platform. Browser builds use GoScript, so TinyGo is always opt-in for
// supported non-browser targets.
func DefaultTinyGoEnabled(_ bldr_platform.Platform, _ bool) bool {
	return false
}

// ResolveTinyGoEnabled resolves TinyGo policy and validates supported platforms.
func ResolveTinyGoEnabled(
	buildPlatform bldr_platform.Platform,
	enableTinygoOpt enabled.Enabled,
	defaultEnabled bool,
) (bool, error) {
	mode, err := ResolveGoCompiler(
		buildPlatform,
		resolveLegacyTinyGoMode(enableTinygoOpt),
		defaultEnabled,
	)
	if err != nil {
		return false, err
	}
	return mode.IsTinyGo(), nil
}

func resolveLegacyTinyGoMode(enableTinygoOpt enabled.Enabled) GoCompiler {
	switch enableTinygoOpt {
	case enabled.Enabled_ENABLE:
		return GoCompilerTinyGo
	case enabled.Enabled_DISABLE:
		return GoCompilerGo
	default:
		return GoCompilerDefault
	}
}
