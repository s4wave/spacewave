package backup_restore

// ManualAction describes one follow-up step the user must take after restore
// finishes (for example, re-enrolling a hardware-bound key or retiring a lost Mac).
type ManualAction struct {
	// Category classifies the action such as hardware_key, closed_space, or lost_device.
	Category string
	// Item names the affected key, Space, or Device.
	Item string
	// Detail explains what the user should do.
	Detail string
}
