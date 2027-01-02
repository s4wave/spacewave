//go:build !js

package bldr_project_starlark

import (
	"math"
	"strings"
	"testing"
	"testing/fstest"

	"go.starlark.net/starlark"
)

// TestValueToJSONRejectsNonFiniteFloat verifies NaN and +/-Inf floats return
// an error instead of producing invalid JSON.
func TestValueToJSONRejectsNonFiniteFloat(t *testing.T) {
	for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if got, err := valueToJSON(starlark.Float(f)); err == nil {
			t.Fatalf("valueToJSON(%v) unexpectedly succeeded with %q", f, string(got))
		}
	}
}

// TestValueToJSONRejectsCyclicList verifies self-referential Starlark lists
// return a nesting error instead of overflowing the Go stack.
func TestValueToJSONRejectsCyclicList(t *testing.T) {
	list := starlark.NewList(nil)
	if err := list.Append(list); err != nil {
		t.Fatal(err)
	}
	if got, err := valueToJSON(list); err == nil {
		t.Fatalf("valueToJSON(cyclic list) unexpectedly succeeded with %q", string(got))
	}
}

// TestEvaluateFSRejectsLoadCycle verifies cyclic load() statements fail with
// a cycle error rather than recursing until stack overflow.
func TestEvaluateFSRejectsLoadCycle(t *testing.T) {
	fsys := fstest.MapFS{
		"bldr.star": &fstest.MapFile{Data: []byte("load(\"a.star\", \"x\")\n")},
		"a.star":    &fstest.MapFile{Data: []byte("load(\"b.star\", \"y\")\nx = 1\n")},
		"b.star":    &fstest.MapFile{Data: []byte("load(\"a.star\", \"x\")\ny = 2\n")},
	}
	_, err := EvaluateFS(t.Context(), fsys, "bldr.star")
	if err == nil {
		t.Fatal("expected cycle error from cyclic load()")
	}
	if !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got: %v", err)
	}
}
