package backup_macos_toolchain

// EnvSetting records one captured key-value toolchain environment variable.
type EnvSetting struct {
	// Key is the environment variable name.
	Key string
	// Value is the captured setting value.
	Value string
}
