package entrypoint_browser_bundle

import (
	"strconv"
	"testing"
)

// TestBrowserRendererSpecDefinesWorkerMode checks that the renderer always
// receives the worker mode. The document falls back to dedicated workers when
// the define is missing, so a build that allows SharedWorkers must say so.
func TestBrowserRendererSpecDefinesWorkerMode(t *testing.T) {
	for _, forceDedicated := range []bool{false, true} {
		spec, err := browserRendererSpec(
			"/src", "/src/bldr", "/build", "", "", "", "", "", "",
			false, false, forceDedicated, false, false, nil, "",
		)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := spec.Defines["BLDR_FORCE_DEDICATED_WORKERS"], strconv.FormatBool(forceDedicated); got != want {
			t.Fatalf("worker mode define = %q, want %q", got, want)
		}
	}
}
