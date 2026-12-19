package os_kconfig_sandbox

import (
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// Config configures a Forge-sandboxed os_kconfig.Engine.
type Config struct {
	// Runtime executes each Kconfig pass inside Forge Bubblewrap isolation.
	Runtime forge_sandbox.SandboxRuntime
	// Consent checks local DevicePolicy approval for SpaceID before launching.
	Consent forge_sandbox.PolicyConsent
	// SpaceID identifies the Space whose DevicePolicy consent is checked.
	SpaceID string
	// BackendID selects the Forge sandbox backend identifier; defaults to bwrap.
	BackendID string
	// ToolRoot is the explicit, dedicated trusted read-only root directory bound
	// as / inside Bubblewrap (containing only toolchain files, never host / or
	// user home). Required; never falls back to host / or home.
	ToolRoot string
	// HelperBinary is the host path to spacewave-kconfig-eval, mounted read-only.
	HelperBinary string
	// BuildrootHostDir optionally points to a trusted worker-local read-only
	// Buildroot host/ sysroot containing the pinned cross-toolchain and
	// host-pahole for final Linux board parity. Never sourced from RPC clients;
	// when empty, Linux Kconfig runs in explicit linux-preview mode.
	BuildrootHostDir string
	// WorkBaseDir optionally holds per-call request/response temp directories.
	WorkBaseDir string
	// Timeout bounds one sandboxed Kconfig pass; defaults to 5 minutes.
	Timeout time.Duration
}
