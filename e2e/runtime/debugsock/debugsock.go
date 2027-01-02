//go:build !js

// Package debugsock adapts a live Spacewave browser tab exposed over
// .bldr/spacewave-debug.sock to the shared e2e/runtime.Runtime contract.
package debugsock

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/e2e/runtime"
	s4wave_debug "github.com/s4wave/spacewave/sdk/debug"
)

// defaultTimeout bounds browser readiness waits over the debug socket.
const defaultTimeout = 30 * time.Second

// EvalClient is the minimal EvalJS subset of SRPCDebugBridgeServiceClient
// required by Adapter, allowing both live sockets and in-process test stubs.
type EvalClient interface {
	// EvalJS evaluates JavaScript in the connected browser tab.
	EvalJS(ctx context.Context, req *s4wave_debug.EvalJSRequest) (*s4wave_debug.EvalJSResponse, error)
}

// Adapter drives e2e scenarios against a live browser tab via spacewave-debug.sock.
type Adapter struct {
	ctx       context.Context
	client    EvalClient
	conn      net.Conn
	timeout   time.Duration
	reconnect func(ctx context.Context) (EvalClient, error)
}

// Dial connects to the Unix domain socket at sockPath and returns an Adapter
// that owns the connection.
func Dial(ctx context.Context, sockPath string, opts Options) (*Adapter, error) {
	// Connect before building the adapter that owns the connection.
	conn, client, err := dialBridge(ctx, sockPath)
	if err != nil {
		return nil, err
	}
	a := New(ctx, client, opts)
	a.conn = conn

	// Redial after a page reload unless the caller reconnects itself.
	if a.reconnect == nil {
		a.reconnect = func(ctx context.Context) (EvalClient, error) {
			// Replace the owned connection, so a retry never strands one.
			conn, client, err := dialBridge(ctx, sockPath)
			if err != nil {
				return nil, err
			}
			_ = a.Close()
			a.conn = conn
			return client, nil
		}
	}
	return a, nil
}

// dialBridge connects to the debug bridge at sockPath. The caller closes the
// connection.
func dialBridge(ctx context.Context, sockPath string) (net.Conn, EvalClient, error) {
	// Dial the debug bridge Unix socket and wrap it in an SRPC client.
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, nil, errors.Wrapf(err, "dial debug socket %s", sockPath)
	}
	client, err := srpc.NewClientWithConn(conn, true, nil)
	if err != nil {
		_ = conn.Close()
		return nil, nil, errors.Wrap(err, "create debug bridge srpc client")
	}
	return conn, s4wave_debug.NewSRPCDebugBridgeServiceClient(client), nil
}

// New constructs an Adapter over an existing EvalClient.
func New(ctx context.Context, client EvalClient, opts Options) *Adapter {
	// Apply defaults when optional fields are omitted.
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &Adapter{
		ctx:       ctx,
		client:    client,
		timeout:   timeout,
		reconnect: opts.ReloadReconnect,
	}
}

// Name returns the runtime identifier used in scenario reports.
func (a *Adapter) Name() string { return "debugsock" }

// Close releases the underlying debug socket connection when owned by Dial.
func (a *Adapter) Close() error {
	if a.conn != nil {
		err := a.conn.Close()
		a.conn = nil
		return err
	}
	return nil
}

// eval executes JS in the live page and returns the stringified result.
func (a *Adapter) eval(code string) (string, error) {
	return a.evalWithin(a.timeout, code)
}

// evalWithin is eval with a bound of its own on the RPC.
func (a *Adapter) evalWithin(timeout time.Duration, code string) (string, error) {
	// Run the RPC within the bound and report an error the page threw.
	ctx, cancel := context.WithTimeout(a.ctx, timeout)
	defer cancel()
	resp, err := a.client.EvalJS(ctx, &s4wave_debug.EvalJSRequest{Code: code})
	if err != nil {
		return "", err
	}
	if resp.GetError() != "" {
		return "", errors.Errorf("eval: %s", resp.GetError())
	}
	return resp.GetResult(), nil
}

// jsString encodes s as a quoted JavaScript string literal.
func jsString(s string) string {
	var arena fastjson.Arena
	return string(arena.NewString(s).MarshalTo(nil))
}

// ResetSession applies the declared session boundary where supported by a live tab.
func (a *Adapter) ResetSession(requirement runtime.SessionRequirement) error {
	// Reject fresh-install boundaries because debugsock attaches to a live install.
	switch requirement {
	case runtime.SessionAny:
		return nil
	case runtime.SessionFresh:
		return a.ReloadPage()
	case runtime.SessionFreshInstall:
		return runtime.Unsupported("reset session", "debugsock attaches to an existing browser install")
	default:
		return errors.Errorf("unsupported session requirement %q", requirement)
	}
}

// OpenRoute navigates the live browser tab to route via hash routing and waits
// for the application root to settle.
func (a *Adapter) OpenRoute(route string) error {
	// Normalize route to a leading slash before updating window.location.hash.
	if !strings.HasPrefix(route, "/") {
		route = "/" + route
	}
	targetHash := "#" + route
	timeoutMS := a.timeout.Milliseconds()
	code := fmt.Sprintf(`(() => new Promise((resolve, reject) => {
		const targetHash = %s;
		const targetPath = %s;
		if (window.location.hash === targetHash || window.location.pathname === targetPath) {
			resolve("ok");
			return;
		}
		const eventName = 's4wave:shell-tab-path-committed';
		let done = false;
		const finish = (err) => {
			if (done) return;
			done = true;
			clearTimeout(timer);
			window.removeEventListener(eventName, onCommit);
			window.removeEventListener('hashchange', onHash);
			if (err) reject(err); else resolve("ok");
		};
		const onCommit = (ev) => {
			const detail = ev instanceof CustomEvent ? ev.detail : null;
			if (detail?.path === targetPath || window.location.hash === targetHash) finish(null);
		};
		const onHash = () => {
			if (window.location.hash === targetHash) finish(null);
		};
		const timer = setTimeout(() => {
			if (window.location.hash === targetHash || window.location.pathname === targetPath) finish(null);
			else finish(new Error('timed out opening route ' + targetPath + ' (now ' + window.location.href + ')'));
		}, %d);
		window.addEventListener(eventName, onCommit);
		window.addEventListener('hashchange', onHash);
		window.location.hash = targetHash;
	}))()`, jsString(targetHash), jsString(route), timeoutMS)

	// Commit the route and wait for the app document to render.
	if _, err := a.eval(code); err != nil {
		return errors.Wrapf(err, "open route %q", route)
	}
	return a.WaitForEvent(runtime.EventAppReady)
}

// ClickControl activates a named control or CSS selector in the live page.
func (a *Adapter) ClickControl(control string) error {
	// Map well-known scenario control aliases to selectors matching devwasm.
	selectors := map[string]string{
		"drive":        "[data-quickstart='drive'], a[href*='/quickstart/drive'], button",
		"up":           "button[title='Up']:not([disabled])",
		"home":         "button[aria-label='Navigate to root'], button[title='Home']:not([disabled])",
		"back":         "button[title='Back']:not([disabled])",
		"forward":      "button[title='Forward']:not([disabled])",
		"delete-space": "button",
		"new-folder":   "button[title='New folder']:not([disabled])",
		"confirm":      "input[placeholder='Folder name']",
	}
	textMatch := ""
	switch control {
	case "drive":
		textMatch = "Create a Drive"
	case "delete-space":
		textMatch = "Delete Space"
	}
	selector := selectors[control]
	if selector == "" {
		selector = control
	}

	// Locate the visible control and dispatch click or Enter confirmation.
	code := fmt.Sprintf(`(() => {
		const isVisible = (el) => {
			const s = getComputedStyle(el);
			return s.display !== 'none' && s.visibility !== 'hidden' && el.getClientRects().length > 0;
		};
		const control = %s;
		const selector = %s;
		const textMatch = %s;
		if (control === 'confirm') {
			const input = Array.from(document.querySelectorAll(selector)).find(isVisible);
			if (!input) throw new Error('confirm input not found');
			input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
			return 'ok';
		}
		const els = Array.from(document.querySelectorAll(selector)).filter(isVisible);
		const target = textMatch ? els.find((el) => el.textContent?.includes(textMatch)) : els[els.length - 1];
		if (!target) throw new Error('control not found: ' + control);
		target.click();
		return 'ok';
	})()`, jsString(control), jsString(selector), jsString(textMatch))
	_, err := a.eval(code)
	return errors.Wrapf(err, "click control %q", control)
}

// DoubleClickContent opens a visible content row matching content.
func (a *Adapter) DoubleClickContent(content string) error {
	// Dispatch a double-click event on the first matching visible row.
	code := fmt.Sprintf(`(() => {
		const isVisible = (el) => {
			const s = getComputedStyle(el);
			return s.display !== 'none' && s.visibility !== 'hidden' && el.getClientRects().length > 0;
		};
		const content = %s;
		const row = Array.from(document.querySelectorAll('[role="row"]')).find((el) => isVisible(el) && el.textContent?.includes(content));
		if (!row) throw new Error('row not found: ' + content);
		row.dispatchEvent(new MouseEvent('dblclick', { bubbles: true, cancelable: true }));
		return 'ok';
	})()`, jsString(content))
	_, err := a.eval(code)
	return errors.Wrapf(err, "double-click %q", content)
}

// Type enters value into a named placeholder field or CSS selector.
func (a *Adapter) Type(field string, value string) error {
	// Resolve plain field names to input placeholder selectors.
	selector := field
	if !strings.ContainsAny(field, "[]#.") {
		selector = fmt.Sprintf("input[placeholder=%q]", field)
	}

	// Update the input value via the native setter so React registers the change.
	code := fmt.Sprintf(`(() => {
		const isVisible = (el) => {
			const s = getComputedStyle(el);
			return s.display !== 'none' && s.visibility !== 'hidden' && el.getClientRects().length > 0;
		};
		const els = Array.from(document.querySelectorAll(%s)).filter(isVisible);
		const input = els[els.length - 1];
		if (!input) throw new Error('input not found: ' + %s);
		const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set;
		if (setter) setter.call(input, %s);
		else input.value = %s;
		input.dispatchEvent(new Event('input', { bubbles: true }));
		input.dispatchEvent(new Event('change', { bubbles: true }));
		return 'ok';
	})()`, jsString(selector), jsString(field), jsString(value), jsString(value))
	_, err := a.eval(code)
	return errors.Wrapf(err, "type %q", field)
}

// UploadFile supplies an in-memory File fixture to a file input control.
func (a *Adapter) UploadFile(target string, file runtime.File) error {
	// Default empty targets to the standard file input selector.
	selector := target
	if selector == "" {
		selector = "input[type='file']"
	}
	mimeType := file.MIMEType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	encoded := base64.StdEncoding.EncodeToString(file.Contents)

	// Reconstruct the File in browser memory and fire the input change event.
	code := fmt.Sprintf(`(() => {
		const inputs = Array.from(document.querySelectorAll(%s));
		const input = inputs[inputs.length - 1];
		if (!(input instanceof HTMLInputElement)) throw new Error('file input not found: ' + %s);
		const bin = atob(%s);
		const bytes = new Uint8Array(bin.length);
		for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
		const dt = new DataTransfer();
		dt.items.add(new File([bytes], %s, { type: %s }));
		input.files = dt.files;
		input.dispatchEvent(new Event('change', { bubbles: true }));
		return 'ok';
	})()`, jsString(selector), jsString(selector), jsString(encoded), jsString(file.Name), jsString(mimeType))
	_, err := a.eval(code)
	return errors.Wrapf(err, "upload file %q", file.Name)
}

// MoveContent drags source onto target inside the visible Drive browser.
func (a *Adapter) MoveContent(source string, target string) error {
	// Dispatch dragover and drop using the Drive app drag payload contract.
	code := fmt.Sprintf(`(() => {
		const isVisible = (el) => {
			const s = getComputedStyle(el);
			return s.display !== 'none' && s.visibility !== 'hidden' && el.getClientRects().length > 0;
		};
		const browser = Array.from(document.querySelectorAll('[data-testid="unixfs-browser"]')).find(isVisible);
		if (!browser) throw new Error('visible Drive browser not found');
		const targetName = %s;
		const sourceName = %s;
		const row = Array.from(browser.querySelectorAll('[role="row"]')).find((el) => isVisible(el) && el.textContent?.includes(targetName));
		if (!row) throw new Error('target row not found: ' + targetName);
		const dt = new DataTransfer();
		dt.setData('application/x-s4wave-app-drag+json', JSON.stringify({
			version: 1,
			items: [{ id: sourceName, label: sourceName, capabilities: [{
				kind: 'movable', value: { case: 'unixfs-entry', value: { unixfsId: 'files', path: '/' + sourceName, isDir: false } }
			}]}]
		}));
		for (const type of ['dragover', 'drop']) {
			row.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer: dt }));
		}
		return 'ok';
	})()`, jsString(target), jsString(source))
	_, err := a.eval(code)
	return errors.Wrapf(err, "move %q to %q", source, target)
}

// DeleteSpace opens the shared object menu and confirms Space deletion.
func (a *Adapter) DeleteSpace() error {
	// Open the object menu, its Settings lens, and the confirmation dialog.
	if err := a.ClickControl("button[aria-label='Open shared object menu']"); err != nil {
		return errors.Wrap(err, "open shared object menu")
	}
	if _, err := a.eval(`(async () => {
		const findText = (text) => Array.from(document.querySelectorAll('button')).find((b) => b.getClientRects().length > 0 && b.textContent?.includes(text));
		const clickText = (text) => {
			const btn = findText(text);
			if (!btn) throw new Error('button not found: ' + text);
			btn.click();
		};
		// Radix tabs select on mouse down, and the lens mounts on the next render.
		const tab = document.querySelector('[role="tab"][aria-label="Settings"]');
		if (!tab) throw new Error('settings lens tab not found');
		tab.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0 }));
		for (let i = 0; i < 50 && !findText('Delete…'); i++) {
			await new Promise((r) => setTimeout(r, 20));
		}
		clickText('Delete…');
		await new Promise((r) => setTimeout(r, 0));
		const input = document.querySelector('[role="dialog"] input');
		if (!input) throw new Error('delete confirmation input not found');
		const name = input.getAttribute('placeholder') || '';
		if (!name) throw new Error('delete confirmation has no space name');
		const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set;
		if (setter) setter.call(input, name); else input.value = name;
		input.dispatchEvent(new Event('input', { bubbles: true }));
		clickText('Delete Space');
		return name;
	})()`); err != nil {
		return errors.Wrap(err, "confirm delete space")
	}
	return a.ExpectAbsent("Delete Space")
}

// ExpectVisible waits via MutationObserver until visible text matching content appears.
func (a *Adapter) ExpectVisible(content string) error {
	return a.waitForText(content, true)
}

// ExpectAbsent waits via MutationObserver until visible text matching content disappears.
func (a *Adapter) ExpectAbsent(content string) error {
	return a.waitForText(content, false)
}

// waitForText subscribes to DOM mutations until text visibility matches wantVisible.
func (a *Adapter) waitForText(content string, wantVisible bool) error {
	// Observe document.body mutations inside the browser with a bounded timeout.
	timeoutMS := a.timeout.Milliseconds()
	code := fmt.Sprintf(`(() => new Promise((resolve, reject) => {
		const content = %s;
		const wantVisible = %t;
		const isVisible = (el) => {
			const s = getComputedStyle(el);
			return s.display !== 'none' && s.visibility !== 'hidden' && el.getClientRects().length > 0;
		};
		const hasVisibleText = () => Array.from(document.querySelectorAll('body *')).some((el) => el.textContent?.includes(content) && isVisible(el));
		const matches = () => hasVisibleText() === wantVisible;
		if (matches()) { resolve('ok'); return; }
		const observer = new MutationObserver(() => {
			if (!matches()) return;
			clearTimeout(timer);
			observer.disconnect();
			resolve('ok');
		});
		const timer = setTimeout(() => {
			observer.disconnect();
			reject(new Error((wantVisible ? 'expected visible: ' : 'expected absent: ') + content));
		}, %d);
		observer.observe(document.body, { subtree: true, childList: true, attributes: true, characterData: true });
	}))()`, jsString(content), wantVisible, timeoutMS)
	_, err := a.eval(code)
	return err
}

// ExpectRoute verifies that the active browser URL contains route.
func (a *Adapter) ExpectRoute(route string) error {
	// Read window.location.href and compare against the expected substring.
	got, err := a.eval(`window.location.href`)
	if err != nil {
		return errors.Wrap(err, "read page url")
	}
	got = strings.Trim(got, `"`)
	if !strings.Contains(got, route) {
		return errors.Errorf("expected route %q, got %q", route, got)
	}
	return nil
}

// WaitForEvent waits for a named Spacewave browser readiness transition.
func (a *Adapter) WaitForEvent(event runtime.Event) error {
	// Dispatch readiness waits to event-specific DOM MutationObservers.
	timeoutMS := a.timeout.Milliseconds()
	var predicate string
	switch event {
	case runtime.EventAppReady:
		predicate = `Boolean(document.body && document.body.innerText.trim().length > 0)`
	case runtime.EventDriveReady:
		predicate = `Array.from(document.querySelectorAll('[data-testid="unixfs-browser"]')).some((el) => el.getClientRects().length > 0)`
	case runtime.EventDriveSettled:
		predicate = `!document.querySelector('[data-testid="drive-loading"]')`
	case runtime.EventContentReady:
		predicate = `Boolean(document.querySelector('main, [role="main"], [data-testid="object-viewer"]'))`
	default:
		return errors.Errorf("unsupported event %q", event)
	}
	code := fmt.Sprintf(`(() => new Promise((resolve, reject) => {
		const ready = () => %s;
		if (ready()) { resolve('ok'); return; }
		const observer = new MutationObserver(() => {
			if (!ready()) return;
			clearTimeout(timer);
			observer.disconnect();
			resolve('ok');
		});
		const timer = setTimeout(() => {
			observer.disconnect();
			reject(new Error('timed out waiting for event ' + %s));
		}, %d);
		observer.observe(document.documentElement, { subtree: true, childList: true, attributes: true, characterData: true });
	}))()`, predicate, jsString(string(event)), timeoutMS)
	_, err := a.eval(code)
	return errors.Wrapf(err, "wait for %s", event)
}

// OpenSecondTab is unsupported over a single-tab debug socket bridge.
func (a *Adapter) OpenSecondTab(string) (runtime.Tab, error) {
	return nil, runtime.Unsupported("open second tab", "debugsock controls a single attached browser tab")
}

// BackgroundTab is unsupported over a single-tab debug socket bridge.
func (a *Adapter) BackgroundTab(runtime.Tab) error {
	return runtime.Unsupported("background tab", "debugsock controls a single attached browser tab")
}

// ReloadPage reloads the attached browser tab and waits until the debug bridge
// answers from the reloaded document.
func (a *Adapter) ReloadPage() error {
	// Mark the current document, then reload on the next microtask so EvalJS
	// answers first.
	if _, err := a.eval(`(() => {
		globalThis.__s4waveReloadPending = true;
		queueMicrotask(() => window.location.reload());
		return 'reloading';
	})()`); err != nil {
		return errors.Wrap(err, "trigger page reload")
	}

	// Retry until a document without the mark answers.
	deadline := time.NewTimer(a.timeout)
	defer deadline.Stop()
	for {
		if a.pingReloaded() {
			return nil
		}
		wait := time.NewTimer(150 * time.Millisecond) //gostyle:timer deadline
		select {
		case <-a.ctx.Done():
			wait.Stop()
			return a.ctx.Err()
		case <-deadline.C:
			wait.Stop()
			return errors.New("timed out waiting for debug bridge after page reload")
		case <-wait.C:
		}
	}
}

// reloadPingTimeout bounds one readiness probe. A probe the old document
// accepted and never answered must not use up the whole reload wait.
const reloadPingTimeout = 2 * time.Second

// pingReloaded reconnects when configured and reports whether a document other
// than the one ReloadPage marked answers.
func (a *Adapter) pingReloaded() bool {
	// Replace the client when the adapter knows how to reconnect.
	if a.reconnect != nil {
		next, err := a.reconnect(a.ctx)
		if err != nil {
			return false
		}
		a.client = next
	}

	// The marked document is still going away.
	state, err := a.evalWithin(min(a.timeout, reloadPingTimeout), `globalThis.__s4waveReloadPending ? 'stale' : document.readyState`)
	return err == nil && strings.Trim(state, `"`) != "stale"
}

// RestartWorkerHost is unsupported over the live tab debug socket.
func (a *Adapter) RestartWorkerHost() error {
	return runtime.Unsupported("restart worker host", "debugsock cannot restart the host worker process")
}

// CaptureFailureArtifacts snapshots the failing page state (failure.json and
// dom.html) into dir/<sanitized-scenario> for post-mortem inspection.
func (a *Adapter) CaptureFailureArtifacts(dir string, scenarioName string, cause error) (string, error) {
	// Create a deterministic subdirectory for the failing scenario.
	safe := strings.NewReplacer("/", "_", " ", "_", ":", "_", "*", "_").Replace(scenarioName)
	outDir := filepath.Join(dir, safe)
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return "", errors.Wrap(err, "create failure artifact dir")
	}

	// Collect page URL, title, visible text excerpt, and outer HTML best-effort.
	artifact := FailureArtifact{
		Scenario:   scenarioName,
		Runtime:    a.Name(),
		Error:      cause.Error(),
		CapturedAt: time.Now().UTC().Format(time.RFC3339),
	}
	raw, err := a.eval(`JSON.stringify({
		url: window.location.href,
		title: document.title,
		readyState: document.readyState,
		textExcerpt: (document.body?.innerText || '').slice(0, 4000),
		html: (document.documentElement?.outerHTML || '').slice(0, 131072)
	})`)
	var domHTML string
	if err == nil && raw != "" {
		// Parse the JSON snapshot via fastjson, unwrapping quoted EvalJS strings.
		var p fastjson.Parser
		if v, parseErr := p.Parse(raw); parseErr == nil {
			if v.Type() == fastjson.TypeString {
				if inner, innerErr := p.ParseBytes(v.GetStringBytes()); innerErr == nil {
					v = inner
				}
			}
			artifact.URL = string(v.GetStringBytes("url"))
			artifact.Title = string(v.GetStringBytes("title"))
			artifact.ReadyState = string(v.GetStringBytes("readyState"))
			artifact.TextExcerpt = string(v.GetStringBytes("textExcerpt"))
			domHTML = string(v.GetStringBytes("html"))
		}
	}

	// Encode failure.json via fastjson and write failure.json and dom.html.
	if err := os.WriteFile(filepath.Join(outDir, "failure.json"), encodeFailureArtifact(artifact), 0o640); err != nil {
		return "", errors.Wrap(err, "write failure.json")
	}
	if domHTML != "" {
		if err := os.WriteFile(filepath.Join(outDir, "dom.html"), []byte(domHTML), 0o640); err != nil {
			return "", errors.Wrap(err, "write dom.html")
		}
	}
	return outDir, nil
}

// encodeFailureArtifact serializes a FailureArtifact without reflection.
func encodeFailureArtifact(artifact FailureArtifact) []byte {
	// Populate scenario identity and failure metadata fields.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("scenario", arena.NewString(artifact.Scenario))
	obj.Set("runtime", arena.NewString(artifact.Runtime))
	obj.Set("error", arena.NewString(artifact.Error))
	obj.Set("capturedAt", arena.NewString(artifact.CapturedAt))

	// Populate captured browser page fields and marshal JSON bytes.
	obj.Set("url", arena.NewString(artifact.URL))
	obj.Set("title", arena.NewString(artifact.Title))
	obj.Set("readyState", arena.NewString(artifact.ReadyState))
	obj.Set("textExcerpt", arena.NewString(artifact.TextExcerpt))
	return obj.MarshalTo(nil)
}

var _ runtime.Runtime = (*Adapter)(nil)
