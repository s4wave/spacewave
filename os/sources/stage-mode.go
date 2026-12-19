package os_sources

// StageMode controls whether StagePlan requires a live isolated Forge Sandbox
// Worker (production default) or explicitly permits hermetic fixture-only
// in-process staging for cross-platform unit tests.
type StageMode string

const (
	// StageModeSandbox is the production default. Providers fail closed unless a
	// live SandboxExecutor and non-host ToolRoot are supplied.
	StageModeSandbox StageMode = ""
	// StageModeFixtureOnly explicitly opts into hermetic in-process archive
	// staging for unit tests where no Linux bwrap Worker is present.
	StageModeFixtureOnly StageMode = "fixture_only"
)

// Valid reports whether m is a recognized StageMode.
func (m StageMode) Valid() bool {
	return m == StageModeSandbox || m == StageModeFixtureOnly
}
