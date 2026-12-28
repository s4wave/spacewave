package desktop_tray

// DesktopTrayEntry describes one projected tray row.
type DesktopTrayEntry struct {
	// Id uniquely identifies the tray row.
	Id string
	// Kind selects the row rendering semantics.
	Kind DesktopTrayEntryKind
	// Label is the display text for the row.
	Label string
	// Active marks whether the row is active.
	Active bool
	// Enabled marks whether the row can be invoked.
	Enabled bool
	// Action describes the action triggered by the row.
	Action *DesktopTrayAction
	// Order sorts rows in ascending order.
	Order int32
	// IconState selects the tray icon state associated with the row.
	IconState DesktopTrayIconState
	// Severity indicates the row severity level.
	Severity DesktopTraySeverity
}

// GetId returns the row id.
func (x *DesktopTrayEntry) GetId() string {
	if x == nil {
		return ""
	}
	return x.Id
}

// GetKind returns the row kind.
func (x *DesktopTrayEntry) GetKind() DesktopTrayEntryKind {
	if x == nil {
		return DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_UNSPECIFIED
	}
	return x.Kind
}

// GetLabel returns the row label.
func (x *DesktopTrayEntry) GetLabel() string {
	if x == nil {
		return ""
	}
	return x.Label
}

// GetActive returns whether the row is active.
func (x *DesktopTrayEntry) GetActive() bool {
	if x == nil {
		return false
	}
	return x.Active
}

// GetEnabled returns whether the row is enabled.
func (x *DesktopTrayEntry) GetEnabled() bool {
	if x == nil {
		return false
	}
	return x.Enabled
}

// GetAction returns the row action.
func (x *DesktopTrayEntry) GetAction() *DesktopTrayAction {
	if x == nil {
		return nil
	}
	return x.Action
}

// GetOrder returns the row order.
func (x *DesktopTrayEntry) GetOrder() int32 {
	if x == nil {
		return 0
	}
	return x.Order
}

// GetIconState returns the row icon state.
func (x *DesktopTrayEntry) GetIconState() DesktopTrayIconState {
	if x == nil {
		return DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_UNSPECIFIED
	}
	return x.IconState
}

// GetSeverity returns the row severity.
func (x *DesktopTrayEntry) GetSeverity() DesktopTraySeverity {
	if x == nil {
		return DesktopTraySeverity_DESKTOP_TRAY_SEVERITY_UNSPECIFIED
	}
	return x.Severity
}
