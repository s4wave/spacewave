//go:build !skip_e2e && !js

package releasewasm

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	playwright "github.com/mxschmitt/playwright-go"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
)

// TestBrowserFormatUpgrade writes a Drive with files and a Canvas with the
// older release, then opens the same browser profile with this checkout's
// release and checks that every object and file still reads, across a reload
// and a relaunch. A final relaunch runs the runtime in a dedicated worker so
// the browser volume's format-probe log line reaches the page diagnostics.
// Each profile close and the reload mute the page diagnostics first, because
// tearing down a document ends its runtime clients, which log their
// disconnects as errors.
func TestBrowserFormatUpgrade(t *testing.T) {
	swap := testHarness.upgrade
	if swap == nil {
		t.Skip("set " + releaseUpgradeFromDistEnv + " and " + releaseUpgradeFromPrerenderEnv + " to the older release")
	}
	base := testHarness.getBaseURL()
	profile := t.TempDir()
	marker := "format-upgrade-marker-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	blob := make([]byte, 3<<20)
	rng := rand.NewChaCha8([32]byte{1})
	_, _ = rng.Read(blob)
	files := []playwright.InputFile{
		{Name: "upgrade-note.txt", MimeType: "text/plain", Buffer: []byte(marker + "\n")},
		{Name: "upgrade-blob.bin", MimeType: "application/octet-stream", Buffer: blob},
	}
	names := []string{"getting-started.md", "upgrade-note.txt", "upgrade-blob.bin"}

	// Older release: create the Drive, upload files, and create a Canvas.
	oldDesc := upgradeReleaseDescriptor(t)
	t.Logf("older release generation=%s sharedWorker=%s", oldDesc.GenerationID, oldDesc.ShellAssets.SharedWorker)
	ctx := testHarness.newPersistentBrowserContext(t, profile)
	page, mute := openUpgradePage(t, ctx)
	probes := captureFormatProbe(page)
	upgradeGoto(t, page, base+"/quickstart/drive")
	completeQuickstartDriveIntroIfPresent(t, page)
	if _, failure := waitForQuickstartDriveContentReady(t, page); failure != "" {
		t.Fatalf("older: drive content: %s", failure)
	}
	driveURL := page.URL()
	if err := page.Locator("[data-testid='unixfs-upload-input']").First().SetInputFiles(files); err != nil {
		t.Fatalf("older: upload files: %v", err)
	}
	waitDriveNames(t, page, "older upload", names)
	readBaseline := readUpgradeNote(t, page, marker, "older")
	upgradeGoto(t, page, base+"/quickstart/canvas")
	waitForQuickstartAppRoute(t, page)
	waitUpgradeCanvas(t, page, "older")
	canvasURL := page.URL()
	t.Logf("older: drive=%s canvas=%s note-read=%v probes=%v", driveURL, canvasURL, readBaseline, probes.lines())
	closeUpgradeProfile(t, ctx, mute)
	t.Log("PHASE older-write: PASS")

	// Newer release on the same origin and profile.
	swap.serveNew()
	newDesc := upgradeReleaseDescriptor(t)
	t.Logf("newer release generation=%s sharedWorker=%s", newDesc.GenerationID, newDesc.ShellAssets.SharedWorker)
	if newDesc.GenerationID == oldDesc.GenerationID {
		t.Fatalf("older and newer releases share generation %s", newDesc.GenerationID)
	}
	ctx = testHarness.newPersistentBrowserContext(t, profile)
	page, mute = openUpgradePage(t, ctx)
	probes = captureFormatProbe(page)
	verifyUpgradeContent(t, page, "newer first load", driveURL, canvasURL, names, marker, readBaseline)
	sharedWorker := "/" + strings.TrimPrefix(newDesc.ShellAssets.SharedWorker, "/")
	if swap.servedCount(sharedWorker) == 0 {
		t.Logf("newer SharedWorker %s not fetched on first load; reloading", sharedWorker)
	}
	// The older release's service worker still controls the first load, so
	// that document can run the older client, and the reload tears it down.
	// Mute its diagnostics like a profile close, and check the document the
	// reload loads with diagnostics of its own.
	mute()
	if _, err := page.Reload(); err != nil {
		t.Fatalf("newer: reload: %v", err)
	}
	mute = testHarness.attachPageDiagnostics(t, page)
	waitForLiveApp(t, page)
	verifyUpgradeContent(t, page, "newer reload", driveURL, canvasURL, names, marker, readBaseline)
	if n := swap.servedCount(sharedWorker); n == 0 && newDesc.ShellAssets.SharedWorker != oldDesc.ShellAssets.SharedWorker {
		t.Errorf("newer SharedWorker %s was never fetched; the newer client did not run", sharedWorker)
	} else if n == 0 {
		// Both releases ship the same content-hashed worker, so a cached copy
		// is the newer one too. Only the newer build logs the format probe.
		if len(probes.lines()) == 0 {
			t.Errorf("unchanged SharedWorker %s and no format probe; the newer client did not run", sharedWorker)
		} else {
			t.Logf("newer SharedWorker %s unchanged and cached; format probe shows the newer client", sharedWorker)
		}
	} else {
		t.Logf("newer SharedWorker %s fetched %d times", sharedWorker, n)
	}
	t.Logf("newer shared-worker probes=%v", probes.lines())
	closeUpgradeProfile(t, ctx, mute)
	if !t.Failed() {
		t.Log("PHASE newer-read-reload: PASS")
	}

	// Relaunch with a dedicated-worker runtime to read the format probe.
	ctx = testHarness.newPersistentBrowserContext(t, profile)
	page, mute = openUpgradePage(t, ctx)
	script := `Object.defineProperty(globalThis, 'SharedWorker', { configurable: true, value: undefined })`
	if err := page.AddInitScript(playwright.Script{Content: &script}); err != nil {
		t.Fatalf("dedicated: init script: %v", err)
	}
	probes = captureFormatProbe(page)
	verifyUpgradeContent(t, page, "newer dedicated relaunch", driveURL, canvasURL, names, marker, readBaseline)
	select {
	case <-probes.seen:
	case <-time.After(60 * time.Second):
	}
	lines := probes.lines()
	t.Logf("dedicated probes=%v", lines)
	format := "format=" + strconv.Itoa(store_kvkey.FormatVersion)
	switch {
	case len(lines) == 0:
		t.Errorf("format probe line not captured")
	case !strings.Contains(strings.Join(lines, "\n"), format):
		t.Errorf("format probe does not report %s: %v", format, lines)
	}
	closeUpgradeProfile(t, ctx, mute)
	if !t.Failed() {
		t.Log("PHASE newer-relaunch-format: PASS")
	}
}

// upgradeReleaseDescriptor reads the release the origin serves now.
func upgradeReleaseDescriptor(t *testing.T) *browserReleaseDescriptor {
	t.Helper()
	desc, err := testHarness.browserRelease(t.Context())
	if err != nil {
		t.Fatalf("read browser release: %v", err)
	}
	return desc
}

// openUpgradePage opens a page in the profile with browser diagnostics and
// returns their mute callback.
func openUpgradePage(t *testing.T, ctx playwright.BrowserContext) (playwright.Page, func()) {
	t.Helper()
	page, err := ctx.NewPage()
	if err != nil {
		t.Fatalf("new page: %v", err)
	}
	return page, testHarness.attachPageDiagnostics(t, page)
}

// upgradeGoto navigates and waits for the live application.
func upgradeGoto(t *testing.T, page playwright.Page, url string) {
	t.Helper()
	if _, err := page.Goto(url); err != nil {
		t.Fatalf("goto %s: %v", url, err)
	}
	waitForLiveApp(t, page)
}

// waitDriveNames waits until the Drive listing shows every name.
func waitDriveNames(t *testing.T, page playwright.Page, phase string, names []string) {
	t.Helper()
	browser := page.Locator("[data-testid='unixfs-browser']:visible").First()
	for _, name := range names {
		err := browser.Locator(`text="` + name + `"`).First().WaitFor(playwright.LocatorWaitForOptions{
			Timeout: new(float64(browserWaitMS)),
		})
		if err != nil {
			dumpPageState(t, page)
			t.Fatalf("%s: %s not listed: %v", phase, name, err)
		}
	}
	t.Logf("%s: listed %v", phase, names)
}

// readUpgradeNote opens the uploaded note and reports whether its contents
// rendered.
func readUpgradeNote(t *testing.T, page playwright.Page, marker, phase string) bool {
	t.Helper()
	note := page.Locator("[data-testid='unixfs-browser']:visible").First().Locator(`text="upgrade-note.txt"`).First()
	if err := note.Dblclick(); err != nil {
		t.Logf("%s: open note: %v", phase, err)
		return false
	}
	// The viewer may render into a shell tab that is not in front, so the
	// contents reaching the DOM is the proof that the file read.
	err := page.GetByText(marker).First().WaitFor(playwright.LocatorWaitForOptions{
		State:   playwright.WaitForSelectorStateAttached,
		Timeout: playwright.Float(60_000),
	})
	if err != nil {
		t.Logf("%s: note contents did not render: %v", phase, err)
		return false
	}
	t.Logf("%s: note contents read", phase)
	return true
}

// waitUpgradeCanvas waits for the Canvas viewport and its file node.
func waitUpgradeCanvas(t *testing.T, page playwright.Page, phase string) {
	t.Helper()
	canvas := page.Locator("[data-testid='canvas-viewport']:visible").First()
	if err := canvas.WaitFor(playwright.LocatorWaitForOptions{Timeout: new(float64(browserWaitMS))}); err != nil {
		dumpPageState(t, page)
		t.Fatalf("%s: canvas did not render: %v", phase, err)
	}
	t.Logf("%s: canvas rendered", phase)
}

// verifyUpgradeContent reads the Drive listing, the note and the Canvas.
func verifyUpgradeContent(
	t *testing.T,
	page playwright.Page,
	phase, driveURL, canvasURL string,
	names []string,
	marker string,
	readBaseline bool,
) {
	t.Helper()
	upgradeGoto(t, page, driveURL)
	waitDriveNames(t, page, phase, names)
	if readBaseline && !readUpgradeNote(t, page, marker, phase) {
		t.Errorf("%s: the note read with the older release but not now", phase)
	}
	upgradeGoto(t, page, canvasURL)
	waitUpgradeCanvas(t, page, phase)
}

// formatProbe collects the format-probe console lines of a page and its
// dedicated workers. seen closes at the first line.
type formatProbe struct {
	mu    sync.Mutex
	found []string
	seen  chan struct{}
}

// captureFormatProbe starts collecting the page's format-probe lines.
func captureFormatProbe(page playwright.Page) *formatProbe {
	p := &formatProbe{seen: make(chan struct{})}
	record := func(msg playwright.ConsoleMessage) {
		text := msg.Text()
		if !strings.Contains(text, "format-probe") {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if len(p.found) == 0 {
			close(p.seen)
		}
		p.found = append(p.found, text)
	}
	page.OnConsole(record)
	page.OnWorker(func(w playwright.Worker) { w.OnConsole(record) })
	return p
}

// lines returns the format-probe lines collected so far.
func (p *formatProbe) lines() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.found)
}

// closeUpgradeProfile mutes the page's diagnostics, then closes the browser
// so its workers and locks end.
func closeUpgradeProfile(t *testing.T, ctx playwright.BrowserContext, mute func()) {
	t.Helper()
	mute()
	if err := ctx.Close(); err != nil {
		t.Fatalf("close profile: %v", err)
	}
}
