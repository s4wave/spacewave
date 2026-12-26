//go:build !skip_e2e && !js

// Package pagereport describes what Electron renderer pages show, so a wait
// that gives up can say what it saw instead.
package pagereport

import (
	"fmt"
	"strings"
	"time"
)

// Page is a renderer page that has a URL and evaluates JavaScript.
type Page interface {
	// Evaluate runs a JavaScript expression in the page.
	Evaluate(expression string, arg ...any) (any, error)
	// URL returns the page's current URL.
	URL() string
}

// pageStateScript returns the document's state as JSON. The text and the root
// markup are cut so that a report stays readable in a test log.
const pageStateScript = `() => {
	const root = document.getElementById('bldr-root')
	const cut = (value) => (value ?? '').slice(0, 2000)
	return JSON.stringify({
		title: document.title,
		hash: window.location.hash,
		readyState: document.readyState,
		visibility: document.visibilityState,
		bootStatus: globalThis.__swBootStatus ?? null,
		hasRoot: root !== null,
		rootChildren: root?.childElementCount ?? 0,
		shellLayouts: document.querySelectorAll('.shell-flexlayout').length,
		shellTabs: document.querySelectorAll('.shell-flexlayout .flexlayout__tab_button').length,
		text: cut(document.body?.innerText),
		rootHTML: cut(root?.innerHTML),
	})
}`

// Describe reports the URL and document state of each page, one line per page.
// A page that does not answer within timeout is reported as unresponsive, and
// all pages share that one timeout.
func Describe[P Page](pages []P, timeout time.Duration) string {
	// Say so when there is nothing to describe.
	if len(pages) == 0 {
		return "no app pages are open"
	}

	// Ask every page at once, so that one hung renderer hides no other page.
	states := make([]chan string, len(pages))
	for i, page := range pages {
		states[i] = make(chan string, 1)
		go func() {
			states[i] <- readState(page)
		}()
	}

	// Collect each answer until the shared timeout. Evaluate takes no context,
	// so an unanswered call ends when the driver disconnects.
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	expired := false
	lines := make([]string, len(pages))
	for i, page := range pages {
		state := ""
		if !expired {
			select {
			case state = <-states[i]:
			case <-deadline.C:
				expired = true
			}
		}
		if expired {
			state = takeState(states[i], timeout)
		}
		lines[i] = fmt.Sprintf("page %d %s: %s", i+1, page.URL(), state)
	}
	return strings.Join(lines, "\n")
}

// takeState returns an answer that already arrived, or says that none did.
func takeState(state <-chan string, timeout time.Duration) string {
	select {
	case got := <-state:
		return got
	default:
		return fmt.Sprintf("page did not answer within %s", timeout)
	}
}

// readState returns the page's document state, or why the page gave none.
func readState(page Page) string {
	// Ask the page for its document state.
	raw, err := page.Evaluate(pageStateScript)
	if err != nil {
		return fmt.Sprintf("page state unavailable: %v", err)
	}

	// Require the JSON text the script returns.
	state, ok := raw.(string)
	if !ok {
		return fmt.Sprintf("page state unavailable: unexpected %T", raw)
	}
	return state
}
