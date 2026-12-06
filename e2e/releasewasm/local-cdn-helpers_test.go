//go:build !skip_e2e && !js

package releasewasm

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	playwright "github.com/mxschmitt/playwright-go"
	"github.com/s4wave/spacewave/e2e/drivebench"
)

// localCDNStats captures delivery counters from localCDNHandler so tests can
// measure exact deltas across one navigation or warm reload.
type localCDNStats struct {
	Distribution uint64
	Roots        uint64
	Packs        uint64
	PackBytes    int64
}

// snapshotStats returns the current delivery counters of h.
func (h *localCDNHandler) snapshotStats() localCDNStats {
	return localCDNStats{
		Distribution: h.distribution.Load(),
		Roots:        h.roots.Load(),
		Packs:        h.packs.Load(),
		PackBytes:    h.packBytes.Load(),
	}
}

// statsSince returns the delivery deltas recorded by h since before.
func (h *localCDNHandler) statsSince(before localCDNStats) localCDNStats {
	now := h.snapshotStats()
	return localCDNStats{
		Distribution: now.Distribution - before.Distribution,
		Roots:        now.Roots - before.Roots,
		Packs:        now.Packs - before.Packs,
		PackBytes:    now.PackBytes - before.PackBytes,
	}
}

// requireLocalCDN skips the test unless E2E_RELEASE_WASM_LOCAL_CDN=1 is set
// and returns the active localCDNHandler.
func requireLocalCDN(t *testing.T) *localCDNHandler {
	t.Helper()
	if os.Getenv(localCDNEnv) != "1" {
		t.Skip("set " + localCDNEnv + "=1 to build and serve the local startup CDN")
	}
	return testHarness.server.Handler.(*localCDNHandler)
}

// startupRequiredPlugins lists the startup plugins that must construct exactly
// one worker per boot without double-booting or platform thrash.
var startupRequiredPlugins = []string{"spacewave-core", "spacewave-app"}

// startupStaticWebPkgPlugins lists pure web-package provider manifests that
// serve static assets from assets_fs_ref and must not spawn a worker at boot.
var startupStaticWebPkgPlugins = []string{"spacewave-web", "spacewave-code"}

// countStartupPluginWorkers counts worker.construct-start marks per plugin ID.
func countStartupPluginWorkers(marks []drivebench.StartupMark) map[string]int {
	starts := make(map[string]int)
	for _, mark := range marks {
		if mark.Label == "worker.construct-start" {
			starts[workerPlugin(composedString(mark.Detail["workerId"]))]++
		}
	}
	return starts
}

// assertSingleStartupPluginWorkers fails the test if any required startup
// plugin constructed fewer or more than one worker, or if any static
// web-package-only manifest spawned a worker.
func assertSingleStartupPluginWorkers(t *testing.T, label string, starts map[string]int) {
	t.Helper()
	for _, plugin := range startupRequiredPlugins {
		if count := starts[plugin]; count != 1 {
			t.Errorf("%s created %d workers for %s, want one: %v", label, count, plugin, starts)
		}
	}
	for _, plugin := range startupStaticWebPkgPlugins {
		if count := starts[plugin]; count != 0 {
			t.Errorf("%s created %d workers for static web-pkg manifest %s, want zero: %v", label, count, plugin, starts)
		}
	}
}

// waitForManifestCopiesDone waits until every listed plugin emits a
// manifest-copy.done startup mark on page, failing immediately if any
// manifest-copy.failed mark is observed.
func waitForManifestCopiesDone(t *testing.T, page playwright.Page, plugins []string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		marks := readBundledStartupMarks(t, page)
		assertNoManifestCopyFailures(t, "cold install", marks)
		done := make(map[string]bool, len(plugins))
		for _, mark := range marks {
			if mark.Label == "manifest-copy.done" {
				done[composedString(mark.Detail["pluginId"])] = true
			}
		}
		var pending []string
		for _, plugin := range plugins {
			if !done[plugin] {
				pending = append(pending, plugin)
			}
		}
		if len(pending) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for manifest-copy.done on %v", pending)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// assertNoManifestCopyFailures fails the test if any manifest-copy.failed mark
// was recorded on the timeline.
func assertNoManifestCopyFailures(t *testing.T, label string, marks []drivebench.StartupMark) {
	t.Helper()
	for _, mark := range marks {
		if mark.Label == "manifest-copy.failed" {
			t.Fatalf("%s recorded manifest-copy.failed for %s: %s",
				label,
				composedString(mark.Detail["pluginId"]),
				composedString(mark.Detail["error"]),
			)
		}
	}
}

// writeReleaseStartupTraceIfEnabled captures and saves the runtime trace when
// E2E_RELEASE_WASM_TRACE is enabled.
func writeReleaseStartupTraceIfEnabled(t *testing.T, dir, filename, label string) {
	t.Helper()
	if !releaseStartupTraceEnabled() {
		return
	}
	data, err := captureReleaseStartupTrace(t.Context(), testHarness.browser)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s runtime trace: %s (%d bytes)", label, path, len(data))
}

// writeStartupMarksFile saves the page's startup-mark timeline beside the other
// release-WASM artifacts so slow or failed samples can be attributed later.
func writeStartupMarksFile(t *testing.T, page playwright.Page, prefix string) {
	// Serialize the marks in the page, as the bench reads them.
	t.Helper()
	raw, err := page.Evaluate(`() => JSON.stringify((` + drivebench.StartupMarksScript + `)(), null, 2)`)
	if err != nil {
		t.Fatal(err)
	}
	data, ok := raw.(string)
	if !ok {
		t.Fatalf("startup marks: unexpected %T", raw)
	}

	// Write one file per sample, named by prefix, browser, and timestamp.
	if err := os.MkdirAll(testHarness.artifactDir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%s-%s-%d.marks.json", prefix, testHarness.browserName, time.Now().UnixMilli())
	path := filepath.Join(testHarness.artifactDir, name)
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s marks: %s", prefix, path)
}

// logStartupTopGaps logs the largest consecutive mark-to-mark intervals so
// regressions and remaining startup bottlenecks are immediately visible in
// test output without manually parsing the marks JSON.
func logStartupTopGaps(t *testing.T, label string, marks []drivebench.StartupMark, limit int) {
	t.Helper()
	if len(marks) < 2 || limit <= 0 {
		return
	}

	// Collect every positive interval between consecutive marks.
	type markGap struct {
		dt     int
		from   string
		to     string
		start  int
		end    int
		detail string
	}
	gaps := make([]markGap, 0, len(marks)-1)
	for i := 1; i < len(marks); i++ {
		dt := marks[i].StartMs - marks[i-1].StartMs
		if dt <= 0 {
			continue
		}
		detail := composedString(marks[i].Detail["pluginId"])
		if detail == "" {
			detail = composedString(marks[i].Detail["manifestId"])
		}
		gaps = append(gaps, markGap{
			dt:     dt,
			from:   marks[i-1].Label,
			to:     marks[i].Label,
			start:  marks[i-1].StartMs,
			end:    marks[i].StartMs,
			detail: detail,
		})
	}

	// Sort descending by duration and log the top entries.
	slices.SortFunc(gaps, func(a, b markGap) int {
		return cmp.Compare(b.dt, a.dt)
	})
	if len(gaps) > limit {
		gaps = gaps[:limit]
	}
	for _, g := range gaps {
		suffix := ""
		if g.detail != "" {
			suffix = " (" + g.detail + ")"
		}
		t.Logf("%s gap: %5dms [%d -> %d] %s -> %s%s", label, g.dt, g.start, g.end, g.from, g.to, suffix)
	}
}

// workerPlugin returns the plugin ID of a plugin worker ID, which has the form
// plugin/<id>//generation/<hash>.
func workerPlugin(workerID string) string {
	id, _, _ := strings.Cut(strings.TrimPrefix(workerID, "plugin/"), "//")
	return id
}
