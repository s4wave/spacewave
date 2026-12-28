package status

// BldrDevtoolPluginState describes plugin status.
type BldrDevtoolPluginState int32

const (
	// BldrDevtoolPluginStateUnknown leaves plugin state unset.
	BldrDevtoolPluginStateUnknown BldrDevtoolPluginState = iota
	// BldrDevtoolPluginStateRequested means the plugin has been requested.
	BldrDevtoolPluginStateRequested
	// BldrDevtoolPluginStateRunning means the plugin is running.
	BldrDevtoolPluginStateRunning
	// BldrDevtoolPluginStateErrored means the plugin failed.
	BldrDevtoolPluginStateErrored
)

// String returns the stable display value.
func (s BldrDevtoolPluginState) String() string {
	switch s {
	case BldrDevtoolPluginStateRequested:
		return "requested"
	case BldrDevtoolPluginStateRunning:
		return "running"
	case BldrDevtoolPluginStateErrored:
		return "errored"
	default:
		return "unknown"
	}
}

// BldrDevtoolPluginRow describes one plugin instance row.
type BldrDevtoolPluginRow struct {
	// ID uniquely identifies the plugin instance row.
	ID string
	// PluginID identifies the plugin manifest.
	PluginID string
	// InstanceKey distinguishes multiple instances of the same plugin.
	InstanceKey string
	// State is the current plugin lifecycle state.
	State BldrDevtoolPluginState
	// Summary is a concise status message.
	Summary string
	// Error holds the most recent failure message.
	Error string
	// LastErrorAt records when the last error occurred.
	LastErrorAt string
}

func bldrDevtoolPluginRowEqual(a, b BldrDevtoolPluginRow) bool {
	return a.ID == b.ID &&
		a.PluginID == b.PluginID &&
		a.InstanceKey == b.InstanceKey &&
		a.State == b.State &&
		a.Summary == b.Summary &&
		a.Error == b.Error &&
		a.LastErrorAt == b.LastErrorAt
}
