package os_skiff_import

// SkiffCoreContainer models one container entry in a classic skiff-core
// config.yaml file.
type SkiffCoreContainer struct {
	// Image is the container image reference.
	Image string `json:"image"`
	// Entrypoint overrides the container entrypoint.
	Entrypoint []string `json:"entrypoint"`
	// Cmd sets command arguments.
	Cmd []string `json:"cmd"`
	// Env lists KEY=VALUE environment entries.
	Env []string `json:"env"`
	// Mounts lists host:target[:ro] bind mount strings.
	Mounts []string `json:"mounts"`
	// WorkingDir sets the container working directory.
	WorkingDir string `json:"workingDir"`
	// Privileged enables privileged mode.
	Privileged bool `json:"privileged"`
}
