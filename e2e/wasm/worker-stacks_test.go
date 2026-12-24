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

// logWorkerStacks logs what each shared worker of page's browser is running.
// It pauses a worker several times: a worker stuck in a loop shows the same
// functions each time, and one that runs nothing never pauses. Shared workers
// hold the app's Go programs, so this tells a loop from a deadlock.
func logWorkerStacks(t *testing.T, page playwright.Page) {
	// List the browser's shared workers.
	t.Helper()
	cdp, err := page.Context().Browser().NewBrowserCDPSession()
	if err != nil {
		t.Logf("worker stacks: open CDP session: %v", err)
		return
	}
	defer func() { _ = cdp.Detach() }()
	raw, err := cdp.Send("Target.getTargets", map[string]any{})
	if err != nil {
		t.Logf("worker stacks: list targets: %v", err)
		return
	}
	result, _ := raw.(map[string]any)
	targets, _ := result["targetInfos"].([]any)

	// Sample each one in turn, naming it by its context and script.
	for _, entry := range targets {
		target, _ := entry.(map[string]any)
		if target["type"] != "shared_worker" {
			continue
		}
		name := fmt.Sprintf("context %v %v", target["browserContextId"], target["url"])
		logWorkerStack(t, cdp, target["targetId"], name)
	}
}

// logWorkerStack attaches to one worker and logs its stack at each pause.
func logWorkerStack(t *testing.T, cdp playwright.CDPSession, targetID any, name string) {
	// Attach without flattening, so its messages arrive on the browser session.
	t.Helper()
	raw, err := cdp.Send("Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": false})
	if err != nil {
		t.Logf("worker stacks: attach to %s: %v", name, err)
		return
	}
	result, _ := raw.(map[string]any)
	sessionID := result["sessionId"]
	defer func() { _, _ = cdp.Send("Target.detachFromTarget", map[string]any{"sessionId": sessionID}) }()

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
