//go:build !skip_e2e && !js

package wasm

import (
	"fmt"
	"strings"
	"testing"

	playwright "github.com/mxschmitt/playwright-go"
)

const gitQuickstartWaitMS = 240000

func TestGoScriptGitQuickstartLocalCreateReloadParity(t *testing.T) {
	// Skip the test unless the compiler is GoScript.
	compiler, err := ResolveE2EWasmCompiler()
	if err != nil {
		t.Fatalf("resolve wasm compiler: %v", err)
	}
	if compiler != E2EWasmCompilerGoScript {
		t.Skipf("requires %s", E2EWasmCompilerGoScript)
	}

	// Open a clean page and capture its console.
	sess := harness(t).NewCleanPageSession(t)
	console, stopConsole := sess.WatchConsole()
	defer stopConsole()
	defer func() {
		report := DrainCrashReport(console)
		if report.HasCrash() {
			t.Errorf("unexpected browser/WASM crash report during Git quickstart gate: %+v", report)
		}
		if report.HasExitedGoLoop() {
			t.Errorf("unexpected exited-Go loop during Git quickstart gate: %+v", report)
		}
	}()

	// Create a Git quickstart and record the repo and worktree routes.
	page := sess.Page()
	scenario := createGitQuickstartScenario(t, harness(t), page)
	repoHash := scenario.objectHash(scenario.repoObjectKey)
	worktreeObjectKey := scenario.repoObjectKey + "/worktree"
	worktreeHash := scenario.objectHash(worktreeObjectKey)

	// Require the repo viewer to survive a reload and reopen.
	waitForGitRepoViewerReady(t, page, scenario.repoObjectKey)
	assertGitRouteReloadAndReopen(t, harness(t), page, repoHash, func() {
		waitForGitRepoViewerReady(t, page, scenario.repoObjectKey)
	})

	// Require the empty worktree viewer to survive a reload and reopen.
	NavigateHash(t, harness(t), page, worktreeHash)
	waitForGitWorktreeViewerReady(t, page, worktreeObjectKey)
	assertGitEmptyWorktreeHidesHistoryTab(t, page, worktreeObjectKey)
	assertGitRouteReloadAndReopen(t, harness(t), page, worktreeHash, func() {
		waitForGitWorktreeViewerReady(t, page, worktreeObjectKey)
		assertGitEmptyWorktreeHidesHistoryTab(t, page, worktreeObjectKey)
	})
}

type gitQuickstartScenario struct {
	sessionIndex  uint32
	spaceID       string
	repoObjectKey string
}

func createGitQuickstartScenario(
	t testing.TB,
	h *Harness,
	page playwright.Page,
) *gitQuickstartScenario {
	// Report failures at the caller.
	t.Helper()

	// Use a fixed repository name and object key.
	const repoName = "GoScript Git Row 8"
	const repoObjectKey = "goscript-git-row-8-1"

	// Open the Git wizard.
	WaitForApp(t, page)
	EnableQuickstartTimingLogs(t, page)
	NavigateHash(t, h, page, "#/quickstart/git")
	waitForGitWizardReady(t, page)

	// Create the empty repository and wait for its viewer.
	clickGitWizardText(t, page, "New empty repository")
	clickGitWizardText(t, page, "Next")
	repoNameInput := page.GetByLabel("Repository name").First()
	if err := repoNameInput.Fill(repoName); err != nil {
		t.Fatalf("fill Git repo name: %v\ndebug: %v", err, collectGitQuickstartDebug(page))
	}
	clickGitWizardText(t, page, "Create")
	waitForGitRepoViewerReady(t, page, repoObjectKey)

	// Return the quickstart session, Space, and repository identity.
	sessionIndex, spaceID, err := parseQuickstartRoute(page.URL())
	if err != nil {
		t.Fatalf("parse Git quickstart route: %v", err)
	}
	return &gitQuickstartScenario{
		sessionIndex:  sessionIndex,
		spaceID:       spaceID,
		repoObjectKey: repoObjectKey,
	}
}

func (s *gitQuickstartScenario) objectHash(objectKey string) string {
	return fmt.Sprintf("#/u/%d/so/%s/-/%s", s.sessionIndex, s.spaceID, objectKey)
}

func waitForGitWizardReady(t testing.TB, page playwright.Page) {
	t.Helper()

	for _, text := range []string{"New Git Repository", "Repository Source"} {
		if err := page.Locator("text=" + text).First().WaitFor(
			playwright.LocatorWaitForOptions{Timeout: playwright.Float(gitQuickstartWaitMS)},
		); err != nil {
			t.Fatalf("wait for Git wizard text %q: %v\ndebug: %v", text, err, collectGitQuickstartDebug(page))
		}
	}
}

func clickGitWizardText(t testing.TB, page playwright.Page, text string) {
	t.Helper()

	if err := page.Locator("text=" + text).First().Click(
		playwright.LocatorClickOptions{Timeout: playwright.Float(gitQuickstartWaitMS)},
	); err != nil {
		t.Fatalf("click Git wizard text %q: %v\ndebug: %v", text, err, collectGitQuickstartDebug(page))
	}
}

// waitForGitRepoViewerReady waits for the repo viewer to show the new
// repository's empty state, failing on a load error or a missing repository.
func waitForGitRepoViewerReady(t testing.TB, page playwright.Page, objectKey string) {
	// Report failures at the caller.
	t.Helper()

	// Wait for the empty state's title, key and clone hint.
	_, err := page.WaitForFunction(`(arg) => {
		const objectKey = Array.isArray(arg) ? arg[0] : arg
		const timing =
			globalThis.__s4waveQuickstartTiming ??
			globalThis.__s4wave_debug?.quickstartTiming ??
			null
		if (timing?.state === 'error') {
			throw new Error('Git quickstart failed: ' + (timing.error ?? 'unknown error'))
		}
		const hash = window.location.hash
		if (!hash.includes('/u/') || !hash.includes('/so/') || !hash.endsWith('/' + objectKey)) {
			return false
		}
		const text = document.body.textContent ?? ''
		if (text.includes('Repository not found') || text.includes("Couldn't open this repository")) {
			throw new Error(text.replace(/\s+/g, ' ').slice(0, 1000))
		}
		return text.includes('No commits yet') &&
			text.includes(objectKey) &&
			text.includes('Clone this repository, then push a branch')
	}`, []any{objectKey}, playwright.PageWaitForFunctionOptions{
		Timeout: playwright.Float(gitQuickstartWaitMS),
	})
	if err != nil {
		t.Fatalf("wait for Git repo viewer %q: %v\ndebug: %v", objectKey, err, collectGitQuickstartDebug(page))
	}
}

// waitForGitWorktreeViewerReady waits for the worktree viewer to show its
// tabs, failing on a load error or a missing worktree.
func waitForGitWorktreeViewerReady(t testing.TB, page playwright.Page, objectKey string) {
	// Report failures at the caller.
	t.Helper()

	// Wait for the Files, Working files and Changes tabs beside the key.
	_, err := page.WaitForFunction(`(arg) => {
		const objectKey = Array.isArray(arg) ? arg[0] : arg
		const hash = window.location.hash
			if (!hash.includes('/u/') || !hash.includes('/so/') || !hash.endsWith('/' + objectKey)) {
				return false
			}
			const text = document.body.textContent ?? ''
			if (text.includes('Worktree not found') || text.includes("Couldn't open this worktree") || text.includes("Couldn't load these files") || text.includes("Couldn't load the working files")) {
				throw new Error(text.replace(/\s+/g, ' ').slice(0, 1000))
			}
			return text.includes('Files') &&
				text.includes('Working files') &&
				text.includes('Changes') &&
				text.includes(objectKey)
		}`, []any{objectKey}, playwright.PageWaitForFunctionOptions{
		Timeout: playwright.Float(gitQuickstartWaitMS),
	})
	if err != nil {
		t.Fatalf("wait for Git worktree viewer %q: %v\ndebug: %v", objectKey, err, collectGitQuickstartDebug(page))
	}
}

// assertGitEmptyWorktreeHidesHistoryTab checks that a worktree whose
// repository has no commits offers no History tab and shows its empty state.
func assertGitEmptyWorktreeHidesHistoryTab(t testing.TB, page playwright.Page, objectKey string) {
	// Report failures at the caller.
	t.Helper()

	// Count the History tabs, which need a branch to read.
	if count, err := page.Locator("button:has-text('History')").Count(); err != nil {
		t.Fatalf("count Git worktree History tabs: %v\ndebug: %v", err, collectGitQuickstartDebug(page))
	} else if count != 0 {
		t.Fatalf("expected empty Git worktree to hide History tab, found %d\ndebug: %v", count, collectGitQuickstartDebug(page))
	}

	// Wait for the empty state in place of the files.
	waitForGitWorktreeEmptyState(t, page, objectKey)
}

// waitForGitWorktreeEmptyState waits for the worktree viewer's empty state,
// naming the worktree and its repository's missing commits.
func waitForGitWorktreeEmptyState(t testing.TB, page playwright.Page, objectKey string) {
	// Report failures at the caller.
	t.Helper()

	// Wait for the empty state's title, key and explanation.
	_, err := page.WaitForFunction(`(arg) => {
		const objectKey = Array.isArray(arg) ? arg[0] : arg
		const text = document.body.textContent ?? ''
		return text.includes('No commits yet') &&
			text.includes(objectKey) &&
			text.includes("This worktree's repository has no commits yet.")
	}`, []any{objectKey}, playwright.PageWaitForFunctionOptions{
		Timeout: playwright.Float(gitQuickstartWaitMS),
	})
	if err != nil {
		t.Fatalf("wait for empty Git worktree state %q: %v\ndebug: %v", objectKey, err, collectGitQuickstartDebug(page))
	}
}

func assertGitRouteReloadAndReopen(
	t testing.TB,
	h *Harness,
	page playwright.Page,
	hash string,
	assertReady func(),
) {
	// Report failures at the caller.
	t.Helper()

	// Reload the page and require the viewer.
	if _, err := page.Reload(); err != nil {
		t.Fatalf("reload Git route: %v", err)
	}
	WaitForApp(t, page)
	assertReady()

	// Leave the route and reopen it.
	NavigateHash(t, h, page, "#/")
	NavigateHash(t, h, page, hash)
	assertReady()
}

func collectGitQuickstartDebug(page playwright.Page) any {
	debug, err := page.Evaluate(`() => JSON.stringify({
		url: window.location.href,
		hash: window.location.hash,
		timing: globalThis.__s4waveQuickstartTiming ?? globalThis.__s4wave_debug?.quickstartTiming ?? null,
		startup: globalThis.__swBootStatus ?? null,
		startupMarks: globalThis.__swStartupMarks ?? [],
		appText: document.querySelector('#bldr-root')?.textContent?.replace(/\s+/g, ' ').slice(0, 2000) ?? '',
		inputs: Array.from(document.querySelectorAll('input')).map((input) => ({
			placeholder: input.getAttribute('placeholder'),
			value: input.value,
			checked: input.checked,
		})),
		buttons: Array.from(document.querySelectorAll('button')).map((button) => ({
			text: button.textContent?.replace(/\s+/g, ' ').trim().slice(0, 180) ?? '',
			ariaLabel: button.getAttribute('aria-label') ?? '',
			disabled: button.disabled,
		})),
		headings: Array.from(document.querySelectorAll('h1,h2,h3,[data-slot="loading-title"],[data-slot="loading-detail"]')).map((el) => ({
			tag: el.tagName,
			text: el.textContent?.replace(/\s+/g, ' ').trim().slice(0, 180) ?? '',
		})),
		bodyText: document.body.textContent?.replace(/\s+/g, ' ').slice(0, 2500) ?? '',
	})`)
	if err != nil {
		return "failed to collect Git quickstart debug: " + err.Error()
	}
	if s, ok := debug.(string); ok {
		return strings.TrimSpace(s)
	}
	return debug
}
