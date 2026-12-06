//go:build !skip_e2e && !js

package releasewasm

import (
	"net/url"
	"sync"
	"testing"
	"time"

	playwright "github.com/mxschmitt/playwright-go"
	"github.com/s4wave/spacewave/core/cdn"
)

// TestLocalCDNDriveStartup measures the production landing-to-Drive operation
// over localhost distribution metadata and KVF packs in a fresh browser context.
func TestLocalCDNDriveStartup(t *testing.T) {
	// Require the isolated local CDN fixture for the Drive startup measurement.
	server := requireLocalCDN(t)

	// Observe delivery at the server without disabling browser HTTP caching.
	before := server.snapshotStats()
	page := testHarness.newPage(t)
	if testHarness.browserName == "chromium" {
		cdp, err := testHarness.browser.NewBrowserCDPSession()
		if err != nil {
			t.Fatal(err)
		}
		defer cdp.Detach()
		info, err := cdp.Send("SystemInfo.getInfo", nil)
		if err != nil {
			t.Fatal(err)
		}
		gpu := info.(map[string]any)["gpu"].(map[string]any)
		attributes, _ := gpu["auxAttributes"].(map[string]any)
		t.Logf("Chromium renderer: %v", attributes["glRenderer"])
	}

	// Collect requests that escape the local CDN fixture.
	var mtx sync.Mutex
	var external []string
	page.Context().OnRequest(func(req playwright.Request) {
		// The optional public-content catalog is absent from this fixture.
		// Browser proxy isolation rejects its connection before any remote I/O.
		if req.URL() == cdn.DefaultBaseURL+"/"+cdn.ProvisionedSpaceID+"/root.packedmsg" {
			return
		}
		u, err := url.Parse(req.URL())
		// WebKit reports local module blobs as requests. They perform no
		// network I/O and do not have an HTTP hostname to classify.
		if err == nil && (u.Scheme == "blob" || u.Scheme == "data") {
			return
		}
		if err != nil || u.Hostname() != "127.0.0.1" {
			mtx.Lock()
			external = append(external, req.URL())
			mtx.Unlock()
			return
		}
	})

	// Start exactly where a new visitor starts, before the runtime is booted.
	if _, err := page.Goto(testHarness.baseURL + "/"); err != nil {
		t.Fatal(err)
	}
	clickMS := browserNowMs(t, page)
	if err := page.Locator("a").Filter(playwright.LocatorFilterOptions{HasText: "Create a Drive"}).First().Click(); err != nil {
		t.Fatal(err)
	}
	waitForLiveApp(t, page)
	waitForQuickstartAppRoute(t, page)

	// Verify the Drive quickstart content and golden path become ready.
	readyMS, failure := waitForQuickstartDriveContentReady(t, page)
	if failure != "" {
		t.Fatal(failure)
	}
	completeQuickstartDriveIntroIfPresent(t, page)
	if _, failure := exerciseQuickstartDriveGoldenPath(t, page); failure != "" {
		t.Fatal(failure)
	}
	logQuickstartTiming(t, page)

	// Mixed-platform publication must not replace an admitted startup worker.
	marks := readBundledStartupMarks(t, page)
	writeStartupMarksFile(t, page, "local-cdn-startup")
	logStartupTopGaps(t, "cold-startup", marks, 10)
	assertSingleStartupPluginWorkers(t, "startup", countStartupPluginWorkers(marks))
	writeReleaseStartupTraceIfEnabled(t, testHarness.artifactDir, "local-cdn-startup.trace", "startup")

	// A successful timing must include the remote-loading contract it measures.
	mtx.Lock()
	defer mtx.Unlock()
	stats := server.statsSince(before)
	t.Logf("local CDN startup: navigation=%dms click-to-file=%dms distribution=%d roots=%d pack-requests=%d pack-bytes=%d",
		*readyMS, *readyMS-clickMS, stats.Distribution, stats.Roots, stats.Packs, stats.PackBytes)
	if len(external) != 0 {
		t.Errorf("startup attempted external requests: %v", external)
	}
	if stats.Distribution == 0 || stats.Roots == 0 || stats.Packs == 0 {
		t.Error("startup did not exercise distribution, CDN root, and pack loading")
	}
}

// TestLocalCDNDriveWarmReload measures a returning visitor's warm reload after
// the current release is installed and the previous tab's worker runtime has
// terminated. It verifies single-worker startup, logs the top startup mark
// intervals, and reports CDN delivery deltas.
func TestLocalCDNDriveWarmReload(t *testing.T) {
	// Require the isolated local CDN fixture.
	server := requireLocalCDN(t)

	// Cold-install the current release in a fresh context, wait for background
	// manifest materialization to complete so all startup manifests are local,
	// then close its only page so the worker runtime terminates while OPFS and
	// CacheStorage stay warm.
	ctx := testHarness.newBrowserContext(t)
	page := installCurrentRelease(t, ctx)
	waitForManifestCopiesDone(t, page, []string{"spacewave-core", "spacewave-web", "spacewave-app", "web", "spacewave-code"}, 180*time.Second)
	if err := page.Close(); err != nil {
		t.Fatal(err)
	}

	// Open a fresh page in the warm context and measure time to Drive content.
	before := server.snapshotStats()
	page = testHarness.newPageInContext(t, ctx)
	if _, err := page.Goto(testHarness.baseURL + localCDNDrivePath); err != nil {
		t.Fatal(err)
	}
	waitForLiveApp(t, page)
	readyMS, failure := waitForQuickstartDriveContentReady(t, page)
	if failure != "" {
		t.Fatal(failure)
	}
	logQuickstartTiming(t, page)

	// Record startup marks, top phase gaps, worker counts, and CDN delivery.
	marks := readBundledStartupMarks(t, page)
	writeStartupMarksFile(t, page, "local-cdn-warm-reload")
	logStartupTopGaps(t, "warm-reload", marks, 12)
	starts := countStartupPluginWorkers(marks)
	assertSingleStartupPluginWorkers(t, "warm reload", starts)
	assertNoManifestCopyFailures(t, "warm reload", marks)
	if count := starts["bldr-materializer"]; count != 0 {
		t.Errorf("warm reload spawned %d bldr-materializer workers after local materialization, want zero: %v", count, starts)
	}
	writeReleaseStartupTraceIfEnabled(t, testHarness.artifactDir, "local-cdn-warm-reload.trace", "warm reload")

	stats := server.statsSince(before)
	t.Logf("local CDN warm reload: content=%dms distribution=%d roots=%d pack-requests=%d pack-bytes=%d workers=%v",
		*readyMS, stats.Distribution, stats.Roots, stats.Packs, stats.PackBytes, starts)
}
