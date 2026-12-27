//go:build !skip_e2e && !js

package wasm

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	playwright "github.com/mxschmitt/playwright-go"
)

// workerStackSamples is how many times logWorkerStacks pauses each worker.
const workerStackSamples = 5

// workerAttachWait bounds the wait for another worker to attach.
const workerAttachWait = 3 * time.Second

// workerStackWait bounds the wait for a worker to reach a pause. A busy worker
// with a large script takes several seconds to load the debugger.
const workerStackWait = 30 * time.Second

// logWorkerStacks logs what each dedicated worker of page is running. The
// page's workers hold the app's Go programs. It asks a worker to pause several
// times and gives it a script to run, so each sample tells one of three states:
// functions of the app mean the worker is busy, only the script means it was
// idle and still answers, and no pause within workerStackWait means its thread
// is blocked in a call or too busy to reach the debugger.
func logWorkerStacks(t *testing.T, page playwright.Page) {
	// Attach to the page's workers without flattening, so each one's messages
	// arrive on the page's session. The reply follows the attach events.
	t.Helper()
	cdp, err := page.Context().NewCDPSession(page)
	if err != nil {
		t.Logf("worker stacks: open CDP session: %v", err)
		return
	}
	defer func() { _ = cdp.Detach() }()
	workers := make(chan map[string]any, 64)
	cdp.On("Target.attachedToTarget", func(params map[string]any) {
		select {
		case workers <- params:
		default:
		}
	})
	if _, err := cdp.Send("Target.setAutoAttach", map[string]any{
		"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": false,
	}); err != nil {
		t.Logf("worker stacks: attach to workers: %v", err)
		return
	}

	// Sample each one in turn, naming it by its script.
	count := 0
	for {
		select {
		case params := <-workers:
			target, _ := params["targetInfo"].(map[string]any)
			logWorkerStack(t, cdp, params["sessionId"], fmt.Sprintf("%v %v", target["type"], target["url"]))
			count++
		case <-time.After(workerAttachWait):
			t.Logf("worker stacks: sampled %d workers of %s", count, page.URL())
			return
		}
	}
}

// logWorkerStack logs the stack of the attached worker at each pause.
func logWorkerStack(t *testing.T, cdp playwright.CDPSession, sessionID any, name string) {
	t.Helper()

	// Deliver the stack of each pause.
	paused := make(chan string, 1)
	handler := func(params map[string]any) {
		message, _ := params["message"].(string)
		if params["sessionId"] != sessionID || !strings.Contains(message, `"Debugger.paused"`) {
			return
		}
		select {
		case paused <- formatPausedStack(message):
		default:
		}
	}
	cdp.On("Target.receivedMessageFromTarget", handler)
	defer cdp.RemoveListener("Target.receivedMessageFromTarget", handler)

	// Pause, log and resume until the samples are taken or a pause is missing.
	send := func(message string) {
		_, _ = cdp.Send("Target.sendMessageToTarget", map[string]any{"sessionId": sessionID, "message": message})
	}
	send(`{"id":1,"method":"Debugger.enable"}`)
	defer send(`{"id":2,"method":"Debugger.disable"}`)
	for i := range workerStackSamples {
		send(fmt.Sprintf(`{"id":%d,"method":"Debugger.pause"}`, 10+3*i))
		send(fmt.Sprintf(`{"id":%d,"method":"Runtime.evaluate","params":{"expression":"0//# sourceURL=stack-probe"}}`, 11+3*i))
		select {
		case stack := <-paused:
			t.Logf("worker %s sample %d:%s", name, i, stack)
		case <-time.After(workerStackWait):
			t.Logf("worker %s sample %d: no pause within %s, blocked or too busy", name, i, workerStackWait)
			return
		}
		send(fmt.Sprintf(`{"id":%d,"method":"Debugger.resume"}`, 12+3*i))
		time.Sleep(200 * time.Millisecond)
	}
}

// formatPausedStack lists the functions in a Debugger.paused message, innermost
// first.
func formatPausedStack(message string) string {
	// Report a message the parser refuses instead of dropping the sample.
	var parser fastjson.Parser
	value, err := parser.Parse(message)
	if err != nil {
		return " unreadable: " + err.Error()
	}

	// Name each frame by function and position.
	var out strings.Builder
	for _, frame := range value.GetArray("params", "callFrames") {
		url := string(frame.GetStringBytes("url"))
		fmt.Fprintf(&out, "\n\t%s %s:%d:%d", frame.GetStringBytes("functionName"), url[strings.LastIndex(url, "/")+1:],
			frame.GetInt("location", "lineNumber")+1, frame.GetInt("location", "columnNumber")+1)
	}
	return out.String()
}
