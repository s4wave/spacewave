//go:build !js

package debugsock

// FailureArtifact holds structured diagnostics captured when a scenario fails.
type FailureArtifact struct {
	// Scenario names the failing scenario.
	Scenario string `json:"scenario"`
	// Runtime names the runtime adapter that executed the scenario.
	Runtime string `json:"runtime"`
	// Error holds the failure error string.
	Error string `json:"error"`
	// CapturedAt holds the RFC 3339 capture timestamp.
	CapturedAt string `json:"capturedAt"`
	// URL holds the browser page URL at failure time.
	URL string `json:"url"`
	// Title holds the browser document title at failure time.
	Title string `json:"title"`
	// ReadyState holds document.readyState at failure time.
	ReadyState string `json:"readyState"`
	// TextExcerpt holds a truncated slice of visible page text.
	TextExcerpt string `json:"textExcerpt"`
}
