package desktop_tray

// DesktopTrayEntryKind describes projected tray row semantics.
type DesktopTrayEntryKind int32

const (
	// DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_UNSPECIFIED marks an unset entry kind.
	DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_UNSPECIFIED DesktopTrayEntryKind = 0
	// DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_SECTION marks a section header row.
	DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_SECTION DesktopTrayEntryKind = 1
	// DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_SEPARATOR marks a visual separator row.
	DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_SEPARATOR DesktopTrayEntryKind = 2
	// DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_STATUS marks a status text row.
	DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_STATUS DesktopTrayEntryKind = 3
	// DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_ACTION marks an interactive action row.
	DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_ACTION DesktopTrayEntryKind = 4
	// DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_SUBMENU marks a submenu container row.
	DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_SUBMENU DesktopTrayEntryKind = 5
)

// DesktopTrayActionKind describes selectable action semantics.
type DesktopTrayActionKind int32

const (
	// DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_UNSPECIFIED marks an unset action kind.
	DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_UNSPECIFIED DesktopTrayActionKind = 0
	// DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_OPEN_ROUTE opens an app route.
	DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_OPEN_ROUTE DesktopTrayActionKind = 1
	// DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_NEW_WINDOW opens a new window.
	DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_NEW_WINDOW DesktopTrayActionKind = 2
	// DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_COPY_TEXT copies Value to the clipboard.
	DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_COPY_TEXT DesktopTrayActionKind = 3
	// DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_REVEAL_PATH reveals Value in the file manager.
	DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_REVEAL_PATH DesktopTrayActionKind = 4
	// DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_ATTACHED_HANDLER runs an attached handler.
	DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_ATTACHED_HANDLER DesktopTrayActionKind = 5
	// DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_QUIT quits the application.
	DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_QUIT DesktopTrayActionKind = 6
)

// DesktopTrayIconState describes projected tray icon state.
type DesktopTrayIconState int32

const (
	// DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_UNSPECIFIED marks an unset icon state.
	DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_UNSPECIFIED DesktopTrayIconState = 0
	// DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_NORMAL marks the idle icon state.
	DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_NORMAL DesktopTrayIconState = 1
	// DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_ACTIVE marks active background work.
	DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_ACTIVE DesktopTrayIconState = 2
	// DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_ATTENTION marks items requiring attention.
	DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_ATTENTION DesktopTrayIconState = 3
	// DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_DISCONNECTED marks a disconnected state.
	DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_DISCONNECTED DesktopTrayIconState = 4
	// DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_QUITTING marks shutdown in progress.
	DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_QUITTING DesktopTrayIconState = 5
)

// DesktopTraySeverity describes projected tray row severity.
type DesktopTraySeverity int32

const (
	// DesktopTraySeverity_DESKTOP_TRAY_SEVERITY_UNSPECIFIED marks an unset severity.
	DesktopTraySeverity_DESKTOP_TRAY_SEVERITY_UNSPECIFIED DesktopTraySeverity = 0
	// DesktopTraySeverity_DESKTOP_TRAY_SEVERITY_INFO marks informational severity.
	DesktopTraySeverity_DESKTOP_TRAY_SEVERITY_INFO DesktopTraySeverity = 1
	// DesktopTraySeverity_DESKTOP_TRAY_SEVERITY_WARNING marks warning severity.
	DesktopTraySeverity_DESKTOP_TRAY_SEVERITY_WARNING DesktopTraySeverity = 2
	// DesktopTraySeverity_DESKTOP_TRAY_SEVERITY_CRITICAL marks critical severity.
	DesktopTraySeverity_DESKTOP_TRAY_SEVERITY_CRITICAL DesktopTraySeverity = 3
)

// DesktopTrayAction describes one projected tray action.
type DesktopTrayAction struct {
	// Kind selects the action behavior.
	Kind DesktopTrayActionKind
	// Route is the app route for open-route actions.
	Route string
	// Value carries the text or path payload for the action.
	Value string
}

// GetKind returns the action kind.
func (x *DesktopTrayAction) GetKind() DesktopTrayActionKind {
	if x == nil {
		return DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_UNSPECIFIED
	}
	return x.Kind
}

// GetRoute returns the route.
func (x *DesktopTrayAction) GetRoute() string {
	if x == nil {
		return ""
	}
	return x.Route
}

// GetValue returns the action value.
func (x *DesktopTrayAction) GetValue() string {
	if x == nil {
		return ""
	}
	return x.Value
}
