package logpolicy

import desktop_runtime "github.com/s4wave/spacewave/bldr/web/electron/desktop-runtime"

// Level is the severity used for a desktop tray projection log decision.
type Level uint8

const (
	// LevelDebug logs routine projection churn at debug level.
	LevelDebug Level = iota
	// LevelInfo logs meaningful user-visible projection transitions at info level.
	LevelInfo
)

// Decision describes how to log a desktop tray projection publish result.
type Decision struct {
	// Level is the log severity for the publish result.
	Level Level
	// Message is the log message for the publish result.
	Message string
}

// Classify decides whether a desktop tray projection publish should be logged
// as routine churn or as a meaningful state transition.
func Classify(
	prev *desktop_runtime.DesktopRuntimeState,
	current *desktop_runtime.DesktopRuntimeState,
	changed bool,
) Decision {
	if current == nil || !changed {
		return Decision{
			Level:   LevelDebug,
			Message: "desktop tray projection unchanged",
		}
	}
	if prev == nil ||
		desktopRuntimeStatusClassChanged(prev, current) ||
		desktopRuntimeAttentionChanged(prev, current) ||
		desktopRuntimeUpdateChanged(prev, current) {
		return Decision{
			Level:   LevelInfo,
			Message: "published desktop tray projection",
		}
	}
	return Decision{
		Level:   LevelDebug,
		Message: "desktop tray projection changed",
	}
}

func desktopRuntimeStatusClassChanged(
	prev *desktop_runtime.DesktopRuntimeState,
	current *desktop_runtime.DesktopRuntimeState,
) bool {
	return prev.GetLifecycle() != current.GetLifecycle() ||
		prev.GetHealth() != current.GetHealth() ||
		prev.GetStatusText() != current.GetStatusText()
}

func desktopRuntimeAttentionChanged(
	prev *desktop_runtime.DesktopRuntimeState,
	current *desktop_runtime.DesktopRuntimeState,
) bool {
	// Read both attention item lists.
	prevItems := prev.GetAttentionItems()
	currentItems := current.GetAttentionItems()

	// Treat different attention item counts as a visible change.
	if len(prevItems) != len(currentItems) {
		return true
	}

	// Compare attention items in list order.
	for idx, prevItem := range prevItems {
		if !prevItem.EqualVT(currentItems[idx]) {
			return true
		}
	}

	// Report no attention change after every item matches.
	return false
}

func desktopRuntimeUpdateChanged(
	prev *desktop_runtime.DesktopRuntimeState,
	current *desktop_runtime.DesktopRuntimeState,
) bool {
	// Read the previous and current update records.
	prevUpdate := prev.GetUpdate()
	currentUpdate := current.GetUpdate()

	// Compare readiness when an update record is missing.
	if prevUpdate == nil || currentUpdate == nil {
		return prevUpdate.GetReady() != currentUpdate.GetReady()
	}

	// Detect changes to update readiness.
	if prevUpdate.GetReady() != currentUpdate.GetReady() {
		return true
	}

	// Compare update details only after readiness stays stable.
	return currentUpdate.GetReady() && !prevUpdate.EqualVT(currentUpdate)
}
