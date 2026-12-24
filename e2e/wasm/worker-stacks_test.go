//go:build !js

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

// workerStackWait bounds the wait for a worker to reach a pause.
const workerStackWait = 3 * time.Second

// logWorkerStacks logs what each dedicated worker of page is running. It pauses
// a worker several times: a worker stuck in a loop shows the same functions
// each time, and one that runs nothing never pauses. The page's workers hold
// the app's Go programs, so this tells a loop from a deadlock.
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
		case <-time.After(workerStackWait):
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

	// Pause, log and resume until the samples are taken or the worker is idle.
	send := func(id int, method string) {
		_, _ = cdp.Send("Target.sendMessageToTarget", map[string]any{
			"sessionId": sessionID,
			"message":   fmt.Sprintf(`{"id":%d,"method":%q}`, id, method),
		})
	}
	send(1, "Debugger.enable")
	defer send(2, "Debugger.disable")
	for i := range workerStackSamples {
		send(10+2*i, "Debugger.pause")
		select {
		case stack := <-paused:
			t.Logf("worker %s sample %d:%s", name, i, stack)
		case <-time.After(workerStackWait):
			t.Logf("worker %s sample %d: ran nothing for %s", name, i, workerStackWait)
			return
		}
		send(11+2*i, "Debugger.resume")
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
