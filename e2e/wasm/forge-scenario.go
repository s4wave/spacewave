//go:build !skip_e2e && !js

package wasm

import (
	"testing"

	playwright "github.com/mxschmitt/playwright-go"
)

// ForgeScenario records the forge environment created by the quickstart flow.
type ForgeScenario struct {
	session      *TestSession
	sessionIndex uint32
	spaceID      string
}

// CreateForgeScenario creates a forge environment in a fresh harness session.
func CreateForgeScenario(t testing.TB, h *Harness, session *TestSession) *ForgeScenario {
	t.Helper()

	// Capture the identity produced by this document's setup.
	sessionIndex, spaceID := session.createForgeScenario(t, h)
	return &ForgeScenario{session: session, sessionIndex: sessionIndex, spaceID: spaceID}
}

// createForgeScenario drives the current document through the scenario setup.
func (s *TestSession) createForgeScenario(t testing.TB, h *Harness) (uint32, string) {
	// Report failures at the caller.
	t.Helper()

	// Open the Forge quickstart.
	page := s.page
	WaitForApp(t, page)
	h.navigateHash(t, page, "#/quickstart/forge")
	WaitForForgeViewer(t, page)

	// Parse the quickstart route.
	sessionIndex, spaceID, err := parseQuickstartRoute(page.URL())
	if err != nil {
		t.Fatalf("parse forge route: %v", err)
	}

	return sessionIndex, spaceID
}

// GetSession returns the owning test s.
func (s *ForgeScenario) GetSession() *TestSession { return s.session }

// GetSessionIndex returns the 1-based session index from the quickstart route.
func (s *ForgeScenario) GetSessionIndex() uint32 { return s.sessionIndex }

// GetSpaceID returns the created space identifier from the quickstart route.
func (s *ForgeScenario) GetSpaceID() string { return s.spaceID }

// WaitForForgeViewer waits for a forge viewer shell to render.
func WaitForForgeViewer(t testing.TB, page playwright.Page) {
	t.Helper()

	err := page.Locator("[data-testid='forge-viewer']").First().WaitFor(playwright.LocatorWaitForOptions{
		Timeout: playwright.Float(120000),
	})
	if err != nil {
		body, _ := page.Locator("body").InnerText()
		t.Fatalf("wait for forge viewer at %s: %v; page shows %q", page.URL(), err, trimPageText(body))
	}
}

// WaitForForgeReady waits for the forge dashboard to render with entity counts.
func WaitForForgeReady(t testing.TB, h *Harness, page playwright.Page) {
	t.Helper()

	WaitForForgeViewer(t, page)

	_, err := page.Evaluate(h.Script("wait-for-forge.ts"), map[string]any{
		"deadlineMs": 120000,
	})
	if err != nil {
		t.Fatalf("wait for forge ready: %v", err)
	}
}
