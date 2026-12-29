package backup_macos_toolchain

// Record captures version and installed tool state for one language toolchain.
type Record struct {
	// Kind identifies the toolchain represented by this record.
	Kind Kind
	// Available reports whether the primary toolchain binary was found on PATH.
	Available bool
	// Version holds the primary tool version string.
	Version string
	// SecondaryVersion holds a companion runtime version such as python3 or node.
	SecondaryVersion string
	// Env lists captured environment variables sorted by Key.
	Env []EnvSetting
	// Toolchains lists installed toolchain channels such as rustup toolchains.
	Toolchains []string
	// Targets lists installed compilation targets such as rustup targets.
	Targets []string
	// Packages lists globally installed tools sorted by Name.
	Packages []Package
}
