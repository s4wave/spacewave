//go:build !js

package releasewasm

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/util/gitroot"
	playwright "github.com/mxschmitt/playwright-go"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/cdn"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	e2eharness "github.com/s4wave/spacewave/e2e/harness"
	"github.com/s4wave/spacewave/e2e/releasewasm/artifact"
	"github.com/sirupsen/logrus"
)

const (
	// releaseDistRelPath locates the compiled browser release in the repository.
	releaseDistRelPath = ".bldr-dist/build/js/spacewave-browser/dist"
	// prerenderDistRelPath locates the generated static pages.
	prerenderDistRelPath = "app/prerender/dist"
	// releaseWasmDistDirEnv selects a prebuilt browser release directory.
	releaseWasmDistDirEnv = "E2E_RELEASE_WASM_DIST_DIR"
	// releaseWasmPrerenderDistEnv selects the matching prebuilt static pages.
	releaseWasmPrerenderDistEnv = "E2E_RELEASE_WASM_PRERENDER_DIST_DIR"
	// releaseAuthConfigPath is the path to the harness's local
	// authentication endpoints.
	releaseAuthConfigPath = "/api/auth/config"
)

// browserReleaseDescriptor is parsed field-by-field from browser-release.json
// via fastjson in browserRelease. The descriptor is never marshaled or
// unmarshaled by encoding/json, so it carries no struct tags.
type browserReleaseDescriptor struct {
	// SchemaVersion identifies the browser release descriptor format.
	SchemaVersion int
	// GenerationID identifies the built release.
	GenerationID string
	// ShellAssets lists the browser shell's entrypoints.
	ShellAssets browserReleaseShellAssets
	// PrerenderedRoutes lists routes with generated HTML.
	PrerenderedRoutes []string
	// RequiredStaticAssets lists assets the release must serve.
	RequiredStaticAssets []string
}

// browserReleaseShellAssets holds the shell's scripts, styles, and runtime.
type browserReleaseShellAssets struct {
	// Entrypoint starts the browser shell.
	Entrypoint string
	// ServiceWorker holds the offline worker script path.
	ServiceWorker string
	// SharedWorker holds the shared runtime script path.
	SharedWorker string
	// Wasm holds the runtime binary path when present in the release.
	Wasm string
	// CSS lists the shell's stylesheets.
	CSS []string
}

// harness holds the release server and browser for one suite run.
type harness struct {
	// artifactDir receives diagnostics from the suite.
	artifactDir string
	// distDirs identifies the release assets served by this run.
	distDirs releaseWasmDistDirs
	// baseURL is the local HTTP origin.
	baseURL string
	// browserName selects the Playwright browser engine.
	browserName string
	// repoRoot is the source checkout used to build the release.
	repoRoot string
	// server serves assets until release shuts it down.
	server *http.Server
	// pw is the Playwright driver stopped by release.
	pw *playwright.Playwright
	// browser is the browser process closed by release.
	browser playwright.Browser
	// chromiumPolicy selects the shared Chromium launch configuration.
	chromiumPolicy *e2eharness.ChromiumLaunchPolicy
	// upgrade switches the origin between an older release and this one.
	upgrade *releaseUpgradeSwap
}

// releaseWasmDistDirs pairs browser assets with their prerendered pages.
type releaseWasmDistDirs struct {
	// releaseDist contains the compiled browser assets.
	releaseDist string
	// prerender contains the generated static pages.
	prerender string
}

// boot builds the release and starts its local server and browser.
func boot(ctx context.Context, le *logrus.Entry) (_ *harness, retErr error) {
	// Locate the checkout that supplies the browser release inputs.
	repoRoot, err := gitroot.FindRepoRoot()
	if err != nil {
		return nil, errors.Wrap(err, "find repo root")
	}

	// Own the listening socket before building or starting any browser consumer.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, errors.Wrap(err, "listen for release browser harness")
	}
	defer func() {
		if retErr != nil {
			listener.Close()
		}
	}()

	// Prepare the release assets for the listening origin.
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	baseURL := "http://127.0.0.1:" + port
	var distDirs releaseWasmDistDirs
	if os.Getenv(localCDNEnv) == "1" {
		distDirs, err = prepareLocalCDN(ctx, le, repoRoot, baseURL)
	} else {
		distDirs, err = prepareReleaseWasmDist(ctx, le, repoRoot)
	}
	if err != nil {
		return nil, err
	}

	// Configure browser diagnostics and Chromium launch policy.
	artifactDir := filepath.Join(repoRoot, ".bldr", "e2e-releasewasm", "artifacts")
	browserName, err := releaseWasmBrowserName()
	if err != nil {
		return nil, err
	}
	chromiumPolicy, err := e2eharness.NewChromiumLaunchPolicy(le)
	if err != nil {
		return nil, err
	}

	// Retain the release resources and release them if startup fails.
	h := &harness{
		artifactDir:    artifactDir,
		distDirs:       distDirs,
		baseURL:        baseURL,
		browserName:    browserName,
		repoRoot:       repoRoot,
		chromiumPolicy: chromiumPolicy,
	}
	defer func() {
		if retErr != nil {
			h.release(le)
		}
	}()

	// Serve the release assets on the reserved listening socket.
	handler := releaseHandler(distDirs.releaseDist, distDirs.prerender, baseURL)
	if swap := newReleaseUpgradeSwap(handler, baseURL); swap != nil {
		h.upgrade = swap
		handler = swap
	}
	if os.Getenv(localCDNEnv) == "1" {
		cdnHandler, err := newLocalCDNHandler(handler, os.Getenv(localCDNDelayEnv))
		if err != nil {
			return nil, errors.Wrap(err, localCDNDelayEnv)
		}
		handler = cdnHandler
	}
	h.server = &http.Server{
		Addr:              "127.0.0.1:" + port,
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() {
		if err := h.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			le.WithError(err).Error("release wasm server exited")
		}
	}()

	// Install the Playwright driver for the selected browser.
	le.WithField("browser", browserName).Info("installing playwright driver")
	if err := playwright.Install(&playwright.RunOptions{
		Browsers: []string{browserName},
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
	}); err != nil {
		return nil, errors.Wrap(err, "install playwright")
	}

	// Start and retain the Playwright driver.
	pw, err := playwright.Run()
	if err != nil {
		return nil, errors.Wrap(err, "start playwright")
	}
	h.pw = pw

	// Resolve the browser engine that will consume the release.
	browserType, err := playwrightBrowserType(pw, browserName)
	if err != nil {
		return nil, err
	}

	// Define the browser launch with the local CDN network policy.
	launch := func(gpu bool) (playwright.Browser, error) {
		opts := playwright.BrowserTypeLaunchOptions{Headless: new(true)}
		switch browserName {
		case "chromium":
			opts = e2eharness.ChromiumLaunchOptions(true, gpu)
		case "firefox":
			opts.FirefoxUserPrefs = firefoxUserPrefs
		}
		if os.Getenv(localCDNEnv) == "1" {
			// The static server rejects proxy requests, so all
			// browser network access stays local, including
			// requests made by service and shared workers.
			opts.Proxy = &playwright.Proxy{Server: baseURL, Bypass: new("127.0.0.1,localhost")}
		}
		return browserType.Launch(opts)
	}

	// Launch and retain the selected browser process.
	var browser playwright.Browser
	if browserName == "chromium" {
		browser, err = e2eharness.LaunchChromium(ctx, h.chromiumPolicy, launch)
	} else {
		browser, err = launch(false)
	}
	if err != nil {
		return nil, errors.Wrapf(err, "launch %s", browserName)
	}
	h.browser = browser

	return h, nil
}

// getBaseURL returns the local release origin.
func (h *harness) getBaseURL() string { return h.baseURL }

// firefoxUserPrefs turns off async stack capture. Playwright attaches a
// debugger to every Firefox page, and Firefox captures an async stack at each
// await in a debuggee realm, which a user's browser without devtools never
// does. The capture costs a fifth of the runtime worker's boot CPU.
var firefoxUserPrefs = map[string]any{"javascript.options.asyncstack": false}

// persistentBrowserContextLaunchOptions maps the shared Chromium launch
// options onto a persistent-context launch. Firefox gets firefoxUserPrefs.
// Other browsers keep the default launch options.
func persistentBrowserContextLaunchOptions(
	browserName string,
	gpu bool,
) playwright.BrowserTypeLaunchPersistentContextOptions {
	options := playwright.BrowserTypeLaunchPersistentContextOptions{
		Headless: new(true),
	}
	if browserName == "chromium" {
		launchOptions := e2eharness.ChromiumLaunchOptions(true, gpu)
		options.Headless = launchOptions.Headless
		options.Channel = launchOptions.Channel
		options.Args = launchOptions.Args
	}
	if browserName == "firefox" {
		options.FirefoxUserPrefs = firefoxUserPrefs
	}
	return options
}

// prepareReleaseWasmDist resolves or builds assets matching the current inputs.
func prepareReleaseWasmDist(ctx context.Context, le *logrus.Entry, repoRoot string) (releaseWasmDistDirs, error) {
	// Identify the release inputs and their artifact store.
	identity, err := computeReleaseWasmArtifactIdentity(ctx, repoRoot)
	if err != nil {
		return releaseWasmDistDirs{}, errors.Wrap(err, "compute release artifact identity")
	}
	storeDir := releaseWasmArtifactStoreDir(repoRoot)

	// Validate configured prebuilt assets before choosing a fresh build.
	prebuiltDirs, prebuilt, err := prebuiltReleaseWasmDistDirs(repoRoot)
	if err != nil {
		return releaseWasmDistDirs{}, err
	}
	requireFresh := false
	if prebuilt {
		validationErr := artifact.Validate(prebuiltDirs.releaseDist, prebuiltDirs.prerender, identity)
		if validationErr == nil {
			le.WithFields(logrus.Fields{
				"dist":      prebuiltDirs.releaseDist,
				"identity":  identity.Digest,
				"prerender": prebuiltDirs.prerender,
			}).Info("release artifact cache hit")
			return prebuiltDirs, nil
		}
		requireFresh = true
		le.WithError(validationErr).WithField("identity", identity.Digest).Info("prebuilt release artifact rejected; rebuilding")
	}

	// Resolve the matching release artifact under its build lock.
	resolved, err := e2eharness.Resolve(ctx, le, e2eharness.ResolveOptions{
		LockDir:      storeDir,
		LockName:     "build",
		RequireFresh: requireFresh,
	}, newReleaseShape(le, repoRoot, storeDir, identity))
	if err != nil {
		return releaseWasmDistDirs{}, err
	}
	return releaseWasmDistDirs{
		releaseDist: resolved.releaseDir,
		prerender:   resolved.prerenderDir,
	}, nil
}

// prebuiltReleaseWasmDistDirs resolves the optional pair of prebuilt directories.
func prebuiltReleaseWasmDistDirs(repoRoot string) (releaseWasmDistDirs, bool, error) {
	// Resolve the configured release and prerender directories as a pair.
	distDir := strings.TrimSpace(os.Getenv(releaseWasmDistDirEnv))
	prerenderDir := strings.TrimSpace(os.Getenv(releaseWasmPrerenderDistEnv))
	if distDir == "" && prerenderDir == "" {
		return releaseWasmDistDirs{}, false, nil
	}
	if distDir == "" || prerenderDir == "" {
		return releaseWasmDistDirs{}, true, errors.Errorf("%s and %s must be set together", releaseWasmDistDirEnv, releaseWasmPrerenderDistEnv)
	}
	return releaseWasmDistDirs{
		releaseDist: repoPath(repoRoot, distDir),
		prerender:   repoPath(repoRoot, prerenderDir),
	}, true, nil
}

// repoPath resolves a configured path relative to the repository when needed.
func repoPath(repoRoot, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(repoRoot, path)
}

// releaseWasmBrowserName selects a supported browser from the environment.
func releaseWasmBrowserName() (string, error) {
	name := strings.ToLower(strings.TrimSpace(os.Getenv("E2E_RELEASE_WASM_BROWSER")))
	switch name {
	case "", "chromium":
		return "chromium", nil
	case "firefox":
		return "firefox", nil
	case "webkit":
		return "webkit", nil
	default:
		return "", errors.Errorf("unsupported E2E_RELEASE_WASM_BROWSER %q", name)
	}
}

// releaseWasmBuildScript returns the configured release build command.
func releaseWasmBuildScript() string {
	script := strings.TrimSpace(os.Getenv("E2E_RELEASE_WASM_BUILD_SCRIPT"))
	if script == "" {
		return "build:release:web:e2e"
	}
	return script
}

// buildReleaseWeb builds the release with the selected compiler or lazy fixture.
func buildReleaseWeb(ctx context.Context, repoRoot string) error {
	// Build the lazy plugin fixture when the release proof requests it.
	if os.Getenv("E2E_RELEASE_WASM_LAZY_PLUGIN_FIXTURE") == "1" {
		return runBun(
			ctx,
			repoRoot,
			"run",
			"bldr",
			"--",
			"--state-path=.bldr-dist",
			"--build-type=release",
			"build",
			"-b",
			"release-web-lazy-plugin-fixture",
		)
	}

	// Choose the release compiler and its build command.
	compiler, err := resolveReleaseWasmCompiler()
	if err != nil {
		return err
	}
	if compiler == releaseWasmCompilerGoScript {
		return runBun(ctx, repoRoot, "run", "build:release:web:e2e:goscript")
	}
	if err := applyReleaseWasmTinyGoCompilerEnv(); err != nil {
		return errors.Wrap(err, "apply release wasm TinyGo compiler env")
	}
	if compiler == releaseWasmCompilerTinyGo {
		return runBun(ctx, repoRoot, "run", "build:release:web:e2e:tinygo")
	}
	return runBun(ctx, repoRoot, "run", releaseWasmBuildScript())
}

// playwrightBrowserType resolves the selected browser engine from the driver.
func playwrightBrowserType(pw *playwright.Playwright, browserName string) (playwright.BrowserType, error) {
	switch browserName {
	case "chromium":
		return pw.Chromium, nil
	case "firefox":
		return pw.Firefox, nil
	case "webkit":
		return pw.WebKit, nil
	default:
		return nil, errors.Errorf("unsupported E2E_RELEASE_WASM_BROWSER %q", browserName)
	}
}

// quickstartSmokeArtifactPath returns the path to the current test's smoke
// diagnostics.
func (h *harness) quickstartSmokeArtifactPath(t testing.TB) string {
	t.Helper()

	name := strings.ReplaceAll(t.Name(), "/", "_")
	name = strings.ReplaceAll(name, " ", "_")
	return filepath.Join(h.artifactDir, name+".json")
}

// quickstartRuntimeTraceArtifactPath returns the path to the current test's
// browser trace.
func (h *harness) quickstartRuntimeTraceArtifactPath(t testing.TB) string {
	t.Helper()

	name := strings.ReplaceAll(t.Name(), "/", "_")
	name = strings.ReplaceAll(name, " ", "_")
	return filepath.Join(h.artifactDir, name+".chromium-trace.json")
}

// newPage creates an isolated page with diagnostics attached.
func (h *harness) newPage(t testing.TB) playwright.Page {
	t.Helper()
	page, _ := h.newPageWithDiagnosticsControl(t)
	return page
}

// newBrowserContext gives each test isolated storage. WebKit's ephemeral
// contexts reject OPFS access, so its tests use a temporary persistent profile.
func (h *harness) newBrowserContext(t testing.TB) playwright.BrowserContext {
	// Create isolated browser storage and release it with the test.
	t.Helper()
	var ctx playwright.BrowserContext
	if h.browserName == "webkit" {
		ctx = h.newPersistentBrowserContext(t, t.TempDir())
	} else {
		var err error
		ctx, err = h.browser.NewContext(h.newContextOptions(t))
		if err != nil {
			t.Fatalf("new browser context: %v", err)
		}
	}
	t.Cleanup(func() {
		if err := ctx.Close(); err != nil {
			t.Logf("close browser context: %v", err)
		}
	})

	// Keep the ServiceWorker's diagnostics for a failed test.
	attachServiceWorkerDiagnostics(t, ctx)
	return ctx
}

// attachServiceWorkerDiagnostics keeps a bounded tail of the ServiceWorker's
// lifecycle and console and of the workers' own failed fetches, and logs it
// when the test fails.
// Page diagnostics see page and dedicated worker consoles only: the
// ServiceWorker console reaches the context with no page, and a page request
// the worker answers fails on the page while the worker's own fetch fails here.
func attachServiceWorkerDiagnostics(t testing.TB, ctx playwright.BrowserContext) {
	// Record each line with its time, logging it too when tracing.
	consoleTrace := os.Getenv("E2E_RELEASE_WASM_CONSOLE_TRACE") == "1"
	var mu sync.Mutex
	var tail []string
	record := func(line string) {
		// Stamp and bound the line.
		line = time.Now().Format("15:04:05.000") + " " + line
		if len(line) > consoleTailLineBytes {
			line = line[:consoleTailLineBytes] + "..."
		}
		if consoleTrace {
			t.Logf("browser %s", line)
		}

		// Append the line, dropping the oldest at the bound.
		mu.Lock()
		defer mu.Unlock()
		if len(tail) == consoleTailLines {
			tail = slices.Delete(tail, 0, 1)
		}
		tail = append(tail, line)
	}

	// Record the worker's lifecycle, its console and the workers' own failed
	// fetches.
	ctx.On("serviceworker", func(worker playwright.Worker) {
		record("service worker started: " + worker.URL())
		worker.OnClose(func(worker playwright.Worker) {
			record("service worker closed: " + worker.URL())
		})
	})
	ctx.OnConsole(func(msg playwright.ConsoleMessage) {
		if msg.Page() == nil {
			record("service worker " + msg.Type() + ": " + msg.Text())
		}
	})
	ctx.OnRequestFailed(func(req playwright.Request) {
		// A request with no frame that is not a navigation is a worker's own.
		if req.Frame() != nil || req.IsNavigationRequest() ||
			!isRelevantReleaseWasmRequest(req.URL()) {
			return
		}
		record("worker request failed: " + req.Method() + " " + req.URL() + ": " + req.Failure().Error())
	})

	// Registered after the context's close, so this runs before it and after
	// the page diagnostics, which may fail the test.
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if t.Failed() && len(tail) != 0 {
			t.Logf("browser service worker tail (%d lines):\n%s", len(tail), strings.Join(tail, "\n"))
		}
	})
}

// newPageWithDiagnosticsControl also returns a callback that mutes error capture.
func (h *harness) newPageWithDiagnosticsControl(t testing.TB) (playwright.Page, func()) {
	// Attribute page creation failures to the calling test.
	t.Helper()

	// Create the isolated browser context for this page.
	ctx := h.newBrowserContext(t)

	// Open a page in the isolated browser context.
	page, err := ctx.NewPage()
	if err != nil {
		t.Fatalf("new page: %v", err)
	}

	// Attach browser diagnostics and expose their mute callback.
	muteDiagnostics := h.attachPageDiagnostics(t, page)
	return page, muteDiagnostics
}

// newDedicatedWorkerPage disables SharedWorker before any application script runs.
func (h *harness) newDedicatedWorkerPage(t testing.TB) playwright.Page {
	// Attribute dedicated worker setup failures to the calling test.
	t.Helper()

	// Create isolated browser storage for the dedicated worker.
	ctx := h.newBrowserContext(t)

	// Disable SharedWorker before the page loads application scripts.
	script := `
Object.defineProperty(globalThis, 'SharedWorker', {
	configurable: true,
	value: undefined,
});
`
	if err := ctx.AddInitScript(playwright.Script{Content: &script}); err != nil {
		t.Fatalf("install dedicated-worker init script: %v", err)
	}

	// Open the page that will use the dedicated worker.
	page, err := ctx.NewPage()
	if err != nil {
		t.Fatalf("new page: %v", err)
	}

	// Attach browser diagnostics to the dedicated worker page.
	h.attachPageDiagnostics(t, page)
	return page
}

// newPageInContext adds a page with diagnostics to an existing browser context.
func (h *harness) newPageInContext(t testing.TB, ctx playwright.BrowserContext) playwright.Page {
	// Attribute page creation failures to the calling test.
	t.Helper()

	// Open a page in the supplied browser context and attach diagnostics.
	page, err := ctx.NewPage()
	if err != nil {
		t.Fatalf("new page in context: %v", err)
	}
	h.attachPageDiagnostics(t, page)
	return page
}

// newPersistentBrowserContext opens the selected browser with a persistent profile.
func (h *harness) newPersistentBrowserContext(t testing.TB, userDataDir string) playwright.BrowserContext {
	// Attribute persistent browser setup failures to the calling test.
	t.Helper()

	// Resolve the browser engine and define its persistent profile launch.
	browserType, err := playwrightBrowserType(h.pw, h.browserName)
	if err != nil {
		t.Fatalf("resolve persistent release browser type: %v", err)
	}
	launchPersistent := func(gpu bool) (playwright.BrowserContext, error) {
		// Apply the browser launch policy and device profile to the persistent context.
		options := persistentBrowserContextLaunchOptions(h.browserName, gpu)
		device := h.newContextOptions(t)
		options.Viewport = device.Viewport
		options.Screen = device.Screen
		options.UserAgent = device.UserAgent
		options.DeviceScaleFactor = device.DeviceScaleFactor
		options.IsMobile = device.IsMobile
		options.HasTouch = device.HasTouch

		// Keep persistent browser requests on the local CDN origin.
		if os.Getenv(localCDNEnv) == "1" {
			options.Proxy = &playwright.Proxy{Server: h.baseURL, Bypass: new("127.0.0.1,localhost")}
		}
		return browserType.LaunchPersistentContext(userDataDir, options)
	}

	// Launch the persistent browser context with the selected engine policy.
	var ctx playwright.BrowserContext
	switch h.browserName {
	case "chromium":
		if h.chromiumPolicy == nil {
			t.Fatal("launch persistent release browser context: missing chromium launch policy")
		}
		ctx, err = e2eharness.LaunchChromium(t.Context(), h.chromiumPolicy, launchPersistent)
	default:
		ctx, err = launchPersistent(false)
	}
	if err != nil {
		t.Fatalf("launch persistent release browser context: %v", err)
	}

	// Keep the ServiceWorker's diagnostics for a failed test, since a
	// persistent profile is where its release staging carries over.
	attachServiceWorkerDiagnostics(t, ctx)
	return ctx
}

// consoleTailLines and consoleTailLineBytes bound the console tail a failed
// test logs.
const (
	consoleTailLines     = 400
	consoleTailLineBytes = 2048
)

// attachPageDiagnostics fails the test on captured browser errors unless muted.
func (h *harness) attachPageDiagnostics(t testing.TB, page playwright.Page) func() {
	// Collect browser errors until the caller mutes diagnostics.
	t.Helper()
	var errs []string
	var errsMu sync.Mutex
	muted := false
	recordBrowserError := func(msg string) {
		errsMu.Lock()
		defer errsMu.Unlock()
		if muted {
			return
		}
		errs = append(errs, msg)
	}

	// WebKit reports the proxy's refusal of the public CDN root as two
	// page console errors: a CORS line identifying only the harness origin,
	// and a Fetch API line identifying the URL. Pair each CORS line with a
	// Fetch API line for the refused root, and count any CORS line left
	// over at cleanup.
	var corsRefusals, cdnRootRefusals int
	countRefusal := func(n *int) {
		errsMu.Lock()
		defer errsMu.Unlock()
		if !muted {
			*n++
		}
	}
	muteDiagnostics := func() {
		errsMu.Lock()
		muted = true
		errsMu.Unlock()
	}
	consoleTrace := os.Getenv("E2E_RELEASE_WASM_CONSOLE_TRACE") == "1"

	// Keep the latest console lines so a failed test can show what the page
	// and its workers last reported.
	var consoleTail []string
	recordConsole := func(line string) {
		// Bound each console message retained for test failure diagnostics.
		if len(line) > consoleTailLineBytes {
			line = line[:consoleTailLineBytes] + "..."
		}

		// Append the console message under the browser diagnostics lock.
		errsMu.Lock()
		defer errsMu.Unlock()
		if len(consoleTail) == consoleTailLines {
			consoleTail = slices.Delete(consoleTail, 0, 1)
		}
		consoleTail = append(consoleTail, line)
	}

	// Log top-level navigations, and runtime requests when tracing HTTP.
	page.OnFrameNavigated(func(frame playwright.Frame) {
		if frame.ParentFrame() != nil {
			return
		}
		t.Logf("browser navigated: %s", frame.URL())
	})
	if os.Getenv("E2E_RELEASE_WASM_HTTP_TRACE") == "1" {
		page.OnRequest(func(req playwright.Request) {
			url := req.URL()
			if !isRelevantReleaseWasmRequest(url) {
				return
			}
			t.Logf("browser request: %s %s", req.Method(), url)
		})
		page.OnResponse(func(resp playwright.Response) {
			url := resp.URL()
			if !isRelevantReleaseWasmRequest(url) {
				return
			}
			t.Logf("browser response: %d %s", resp.Status(), url)
		})
	}

	// Record failed requests, keeping aborted ones in the log only.
	page.OnRequestFailed(func(req playwright.Request) {
		// Exclude failed requests outside the release runtime and assets.
		url := req.URL()
		if !isRelevantReleaseWasmRequest(url) {
			return
		}

		// Log browser cancellations and retain other request failures.
		failure := req.Failure().Error()
		msg := "browser request failed: " + req.Method() + " " + url + ": " + failure
		if isBrowserAbortedRequest(failure) {
			t.Log(msg)
			return
		}
		recordBrowserError(msg)
	})

	// Record worker and page console errors and uncaught page errors.
	page.OnWorker(func(worker playwright.Worker) {
		if consoleTrace {
			t.Logf("browser worker: %s", worker.URL())
		}
		worker.OnConsole(func(msg playwright.ConsoleMessage) {
			recordConsole("worker " + msg.Type() + ": " + msg.Text())
			switch msg.Type() {
			case "error":
				if !ignoreBrowserError(msg.Text()) && !h.isExpectedConsoleError(msg) &&
					!h.isRefusedCDNRootError(msg.Text()) {
					recordBrowserError("worker console error: " + msg.Text())
				}
			case "warning":
				if consoleTrace {
					t.Logf("browser worker warning: %s", msg.Text())
				}
			default:
				if consoleTrace {
					t.Logf("browser worker %s: %s", msg.Type(), msg.Text())
				}
			}
		})
		if consoleTrace {
			worker.OnClose(func(worker playwright.Worker) {
				t.Logf("browser worker closed: %s", worker.URL())
			})
		}
	})
	page.On("console", func(msg playwright.ConsoleMessage) {
		recordConsole("page " + msg.Type() + ": " + msg.Text())
		switch msg.Type() {
		case "error":
			switch text := msg.Text(); {
			case h.isRefusedCDNRootError(text):
				countRefusal(&cdnRootRefusals)
			case text == h.proxyCORSRefusal():
				countRefusal(&corsRefusals)
			case !ignoreBrowserError(text) && !h.isExpectedConsoleError(msg):
				t.Logf("browser console error location: %+v", msg.Location())
				recordBrowserError("console error: " + msg.Text())
			}
		case "warning":
			if consoleTrace {
				t.Logf("browser warning: %s", msg.Text())
			}
		default:
			if consoleTrace {
				t.Logf("browser %s: %s", msg.Type(), msg.Text())
			}
		}
	})
	page.On("pageerror", func(err error) {
		msg := browserPageErrorMessage(err)
		if !ignoreBrowserError(msg) {
			recordBrowserError("page error: " + msg)
		}
	})

	// Record failed same-origin responses with the layer that answered.
	var bodyReads sync.WaitGroup
	page.On("response", func(resp playwright.Response) {
		if resp.Status() < 400 {
			return
		}
		url := resp.URL()
		if !strings.HasPrefix(url, h.baseURL) ||
			strings.HasSuffix(url, "/.vite/manifest.json") ||
			h.isExpectedHTTPError(url) {
			t.Logf("browser http warning: %d %s", resp.Status(), url)
			return
		}

		// Read the body off the event goroutine, which must stay free to
		// deliver the Body reply.
		bodyReads.Go(func() {
			recordBrowserError(describeBrowserHTTPError(resp))
		})
	})

	// Fail the test on the recorded errors once pending body reads finish,
	// logging the console tail of a failed test.
	t.Cleanup(func() {
		// Wait for response bodies before inspecting browser diagnostics.
		bodyReads.Wait()
		errsMu.Lock()
		defer errsMu.Unlock()

		// Count proxy refusals that no refused CDN root accounts for.
		if extra := corsRefusals - cdnRootRefusals; extra > 0 {
			errs = append(errs, fmt.Sprintf("console error: %s (%d not for the CDN root)", h.proxyCORSRefusal(), extra))
		}

		// Report the console tail and captured browser errors to the test.
		if t.Failed() || len(errs) != 0 {
			t.Logf("browser console tail (%d lines):\n%s", len(consoleTail), strings.Join(consoleTail, "\n"))
		}
		if len(errs) != 0 {
			t.Fatalf("browser errors: %v", errs)
		}
	})
	return muteDiagnostics
}

// describeBrowserHTTPError describes a failed response with the
// ServiceWorker fetch classification headers and the start of its body. The
// headers and body identify the layer that answered: a classified ServiceWorker
// failure, the runtime, or the origin.
func describeBrowserHTTPError(resp playwright.Response) string {
	// Record the status, URL, and any ServiceWorker classification.
	var msg strings.Builder
	msg.WriteString("http " + strconv.Itoa(resp.Status()) + ": " + resp.URL())
	headers := resp.Headers()
	for _, name := range []string{
		"x-bldr-fetch-source",
		"x-bldr-runtime-fetch-error",
		"x-bldr-plugin-asset-fetch-result",
	} {
		if value := headers[name]; value != "" {
			msg.WriteString(" " + name + "=" + value)
		}
	}

	// Append the start of the body, which carries the runtime's message.
	body, err := resp.Body()
	if err != nil {
		return msg.String() + " body unavailable: " + err.Error()
	}
	if len(body) > 512 {
		body = body[:512]
	}
	return msg.String() + " body=" + strconv.Quote(string(body))
}

// browserPageErrorMessage preserves the browser stack when Playwright supplies it.
func browserPageErrorMessage(err error) string {
	var pwErr *playwright.Error
	if stderrors.As(err, &pwErr) && pwErr.Stack != "" {
		return pwErr.Stack
	}
	return err.Error()
}

// isRelevantReleaseWasmRequest identifies runtime and plugin asset requests.
func isRelevantReleaseWasmRequest(url string) bool {
	if strings.Contains(url, "runtime.wasm") ||
		strings.Contains(url, "runtime-wasm") ||
		strings.Contains(url, "/shw") ||
		strings.Contains(url, "/sw-") ||
		strings.Contains(url, "/b/pd/") ||
		strings.Contains(url, "/b/pa/") ||
		strings.Contains(url, "/b/pkg/") ||
		strings.Contains(url, "/quickstart/drive") ||
		strings.Contains(url, "/entrypoint/") {
		return true
	}
	return false
}

// isExpectedHTTPError identifies endpoints intentionally absent from the static
// release server. The app probes auth configuration even when the release proof
// runs without a cloud auth service, and a local CDN fixture taken down by a
// test fails every CDN request.
func (h *harness) isExpectedHTTPError(url string) bool {
	// The static origin never serves the auth probe.
	if strings.HasSuffix(url, "/api/auth/config") {
		return true
	}

	// The local CDN fixture omits the public catalog and may be taken down.
	if os.Getenv(localCDNEnv) != "1" {
		return false
	}
	if url == publicCDNRootURL {
		return true
	}
	server, ok := h.server.Handler.(*localCDNHandler)
	return ok && server.cdnDown.Load() && strings.Contains(url, "/cdn/")
}

// publicCDNRootURL is the production public CDN root the release fetches.
// The local CDN fixture does not serve it, and the browser proxy refuses it.
var publicCDNRootURL = cdn.DefaultBaseURL + "/" + cdn.ProvisionedSpaceID + "/root.packedmsg"

// isRefusedCDNRootError recognizes WebKit's console error for the public CDN
// root fetch that the harness proxy refused. Refusing every outbound request
// is the designed isolation, and local-cdn-startup_test.go asserts that
// isolation. Any other host or path still counts as a console error.
func (h *harness) isRefusedCDNRootError(text string) bool {
	return os.Getenv(localCDNEnv) == "1" &&
		text == "Fetch API cannot load "+publicCDNRootURL+" due to access control checks."
}

// proxyCORSRefusal is WebKit's console error for a cross-origin request the
// harness proxy refused with 403. The error identifies only the harness origin,
// so the page diagnostics pair the error with a refused CDN root error.
func (h *harness) proxyCORSRefusal() string {
	return "Origin " + h.baseURL + " is not allowed by Access-Control-Allow-Origin. Status code: 403"
}

// isExpectedConsoleError recognizes the browser's resource error for an
// expected HTTP error, such as the auth probe when the static origin is
// unavailable during an offline test.
func (h *harness) isExpectedConsoleError(msg playwright.ConsoleMessage) bool {
	location := msg.Location()
	return location != nil && h.isExpectedHTTPError(location.URL) &&
		strings.HasPrefix(msg.Text(), "Failed to load resource:")
}

// isBrowserAbortedRequest recognizes cancellation during browser navigation.
func isBrowserAbortedRequest(failure string) bool {
	return failure == "cancelled" ||
		failure == "Load request cancelled" ||
		strings.Contains(failure, "net::ERR_ABORTED")
}

// newContextOptions applies the optional Playwright device profile.
func (h *harness) newContextOptions(t testing.TB) playwright.BrowserNewContextOptions {
	// Attribute device profile failures to the calling test.
	t.Helper()

	// Resolve the optional browser device profile requested by the environment.
	deviceName := strings.TrimSpace(os.Getenv("PLAYWRIGHT_BROWSER_DEVICE"))
	if deviceName == "" {
		return playwright.BrowserNewContextOptions{}
	}

	// Require the requested device to exist in the Playwright catalog.
	device := h.pw.Devices[deviceName]
	if device == nil {
		names := make([]string, 0, len(h.pw.Devices))
		for name := range h.pw.Devices {
			names = append(names, name)
		}
		slices.Sort(names)
		t.Fatalf("unknown PLAYWRIGHT_BROWSER_DEVICE %q. Available devices: %s", deviceName, strings.Join(names, ", "))
		return playwright.BrowserNewContextOptions{}
	}

	return playwright.BrowserNewContextOptions{
		Viewport:          device.Viewport,
		Screen:            device.Screen,
		UserAgent:         new(device.UserAgent),
		DeviceScaleFactor: new(device.DeviceScaleFactor),
		IsMobile:          new(device.IsMobile),
		HasTouch:          new(device.HasTouch),
	}
}

// ignoreBrowserError filters expected runtime diagnostics from browser errors.
func ignoreBrowserError(msg string) bool {
	return strings.Contains(msg, "cache disabled") ||
		strings.Contains(msg, "detected ctrl+shift+r") ||
		strings.Contains(msg, "web document is closed") ||
		strings.HasPrefix(msg, "level=debug ") ||
		strings.HasPrefix(msg, "level=info ")
}

// browserRelease fetches and decodes the release descriptor from the local server.
func (h *harness) browserRelease(ctx context.Context) (*browserReleaseDescriptor, error) {
	// Prepare the release descriptor request for the local origin.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+"/browser-release.json", nil)
	if err != nil {
		return nil, err
	}

	// Fetch the release descriptor and own its response body.
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.Errorf("browser-release.json returned %d", resp.StatusCode)
	}

	// Read and decode the release descriptor JSON.
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return nil, err
	}

	// Populate the release descriptor and its asset lists.
	desc := &browserReleaseDescriptor{
		SchemaVersion: v.GetInt("schemaVersion"),
		GenerationID:  string(v.GetStringBytes("generationId")),
		ShellAssets: browserReleaseShellAssets{
			Entrypoint:    string(v.GetStringBytes("shellAssets", "entrypoint")),
			ServiceWorker: string(v.GetStringBytes("shellAssets", "serviceWorker")),
			SharedWorker:  string(v.GetStringBytes("shellAssets", "sharedWorker")),
			Wasm:          string(v.GetStringBytes("shellAssets", "wasm")),
		},
	}
	for _, css := range v.GetArray("shellAssets", "css") {
		desc.ShellAssets.CSS = append(desc.ShellAssets.CSS, string(css.GetStringBytes()))
	}
	for _, route := range v.GetArray("prerenderedRoutes") {
		desc.PrerenderedRoutes = append(desc.PrerenderedRoutes, string(route.GetStringBytes()))
	}
	for _, asset := range v.GetArray("requiredStaticAssets") {
		desc.RequiredStaticAssets = append(desc.RequiredStaticAssets, string(asset.GetStringBytes()))
	}
	return desc, nil
}

// release closes the browser, driver, and HTTP server.
func (h *harness) release(le *logrus.Entry) {
	if h.browser != nil {
		if err := h.browser.Close(); err != nil {
			le.WithError(err).Warn("close browser")
		}
	}
	if h.pw != nil {
		if err := h.pw.Stop(); err != nil {
			le.WithError(err).Warn("stop playwright")
		}
	}
	if h.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.server.Shutdown(ctx); err != nil {
			le.WithError(err).Warn("shutdown release server")
		}
	}
}

// releaseHandler serves release assets and prerendered pages from their roots.
func releaseHandler(distDir, staticDir, endpoint string) http.Handler {
	// Delegate filesystem path resolution to rooted file servers.
	fileServer := http.FileServer(http.Dir(distDir))
	staticServer := http.StripPrefix("/static/", http.FileServer(http.Dir(staticDir)))
	authConfigHandler := releaseAuthConfigHandler(endpoint)

	// Apply release headers before dispatching auth, static, and bundle requests.
	return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		// Apply browser isolation headers before serving the release request.
		rw.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		rw.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")

		// Serve authentication configuration from the local release origin.
		if req.URL.Path == releaseAuthConfigPath {
			authConfigHandler.ServeHTTP(rw, req)
			return
		}

		// Describe compressed runtime assets with their encoding and media type.
		if strings.HasSuffix(req.URL.Path, ".wasm.gz") || strings.HasSuffix(req.URL.Path, ".mjs.gz") {
			rw.Header().Set("Content-Encoding", "gzip")
		}
		if strings.HasSuffix(req.URL.Path, ".wasm.gz") {
			rw.Header().Set("Content-Type", "application/wasm")
		}
		if strings.HasSuffix(req.URL.Path, ".mjs.gz") {
			rw.Header().Set("Content-Type", "application/javascript")
		}

		// Serve prerendered pages before falling back to release bundle assets.
		if strings.HasPrefix(req.URL.Path, "/static/") {
			staticServer.ServeHTTP(rw, req)
			return
		}
		if staticPath, ok := resolveStaticHTML(staticDir, req.URL.Path); ok {
			http.ServeFile(rw, req, staticPath)
			return
		}
		fileServer.ServeHTTP(rw, req)
	})
}

// releaseAuthConfigHandler describes the local authentication endpoints.
func releaseAuthConfigHandler(endpoint string) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		// Require a GET request for the local authentication configuration.
		if req.Method != http.MethodGet {
			rw.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		// Encode the local authentication endpoints as the configuration response.
		resp := &api.AuthConfigResponse{
			SsoBaseUrl:       endpoint + "/api/auth/sso/start",
			ExchangeUrl:      endpoint + "/api/auth/sso/code/exchange",
			ConfirmUrl:       endpoint + "/api/auth/sso/confirm",
			AccountBaseUrl:   endpoint,
			PublicBaseUrl:    endpoint,
			GoogleSsoEnabled: false,
			GithubSsoEnabled: false,
			TurnstileSiteKey: "",
		}
		data, err := resp.MarshalVT()
		if err != nil {
			rw.WriteHeader(http.StatusInternalServerError)
			return
		}

		// Send the encoded authentication configuration to the browser.
		rw.Header().Set("Content-Type", "application/octet-stream")
		rw.WriteHeader(http.StatusOK)
		if _, err := rw.Write(data); err != nil {
			return
		}
	})
}

// resolveStaticHTML maps a route to an existing prerendered HTML page.
func resolveStaticHTML(staticDir, reqPath string) (string, bool) {
	// Normalize the requested prerender route and reject parent traversal.
	clean := strings.Trim(strings.Split(reqPath, "?")[0], "/")
	if clean == "" {
		clean = "index"
	}
	if strings.Contains(clean, "..") {
		return "", false
	}

	// clean rejects ".." above, so the join stays inside staticDir.
	path := filepath.Join(staticDir, clean+".html")

	// #nosec G703 -- traversal rejected above; path stays inside staticDir.
	if _, err := os.Stat(path); err == nil {
		return path, true
	}
	return "", false
}

// runBun runs a build command in dir with output attached to the test process.
func runBun(ctx context.Context, dir string, args ...string) error {
	// Run the release build command with output attached to the test process.
	cmd := exec.CommandContext(ctx, "bun", args...)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
