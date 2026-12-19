package os_sources

// ConfigProvenance traces one effective configuration key or overlay path back
// to its winning layer file and any shadowed lower-priority assignments.
type ConfigProvenance struct {
	// Key is the Kconfig symbol, Buildroot option, or overlay relative path.
	Key string
	// EffectiveValue is the winning value or file digest after layer composition.
	EffectiveValue string
	// WinningLayer names the layer that supplied EffectiveValue.
	WinningLayer string
	// WinningFile is the layer-relative source file path.
	WinningFile string
	// Shadowed lists earlier layer assignments overridden by WinningLayer.
	Shadowed []ShadowedAssignment
}
