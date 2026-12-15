package bldr_plugin

import "os"

// StatePathEnv carries a process plugin's state directory, which keeps its
// contents across the plugin's runs.
const StatePathEnv = "BLDR_PLUGIN_STATE_PATH"

// StateDir returns this process plugin's state directory, or an empty string
// when the process is not a process plugin.
func StateDir() string {
	return os.Getenv(StatePathEnv)
}
