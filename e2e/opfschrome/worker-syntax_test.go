package chrometest

import (
	"testing"

	esbuild "github.com/aperturerobotics/esbuild/pkg/api"
)

// TestWorkerScriptParses checks the worker script without a browser, because the
// tests that run it need Chrome and are usually skipped.
func TestWorkerScriptParses(t *testing.T) {
	result := esbuild.Transform(workerJS, esbuild.TransformOptions{Loader: esbuild.LoaderJS})
	for _, msg := range result.Errors {
		t.Errorf("worker.js:%d: %s: %s", msg.Location.Line, msg.Text, msg.Location.LineText)
	}
}
