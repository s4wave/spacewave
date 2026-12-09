package scenario

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type catalogTraceRuntime struct {
	testRuntime
	routes    []string
	reloaded  int
	failRoute string
}

func (r *catalogTraceRuntime) OpenRoute(route string) error {
	r.routes = append(r.routes, route)
	if r.failRoute != "" && route == r.failRoute {
		return errors.New("injected route break")
	}
	return nil
}

func (r *catalogTraceRuntime) ReloadPage() error {
	r.reloaded++
	return nil
}

func TestCatalogScenariosSelectionAndFailureHook(t *testing.T) {
	// Verify routes.reach, quickstart.create.*, and drive.upload.reload execute cleanly.
	registry := NewRegistry(CatalogScenarios()...)
	rt := &catalogTraceRuntime{testRuntime: testRuntime{name: "debugsock"}}
	report := registry.RunFiltered(context.Background(), rt, RunOptions{
		Patterns: []string{"routes.reach", "quickstart.create.*", "drive.upload.reload"},
	})
	for _, name := range []string{"routes.reach", "quickstart.create.drive", "quickstart.create.canvas", "drive.upload.reload"} {
		if row := report.Row(name, "debugsock"); row.Status != StatusPass {
			t.Fatalf("%s status = %+v, want PASS", name, row)
		}
	}
	if rt.reloaded != 1 {
		t.Fatalf("ReloadPage calls = %d, want 1", rt.reloaded)
	}
	if !slices.Contains(rt.routes, "/pricing") || !slices.Contains(rt.routes, "/quickstart/canvas") {
		t.Fatalf("unexpected visited routes: %v", rt.routes)
	}

	// Verify an injected break marks FAIL and invokes OnFailure.
	var failed []string
	brokenRT := &catalogTraceRuntime{
		testRuntime: testRuntime{name: "debugsock"},
		failRoute:   "/pricing",
	}
	failReport := registry.RunFiltered(context.Background(), brokenRT, RunOptions{
		Patterns: []string{"routes.reach"},
		OnFailure: func(name string, _ error) {
			failed = append(failed, name)
		},
	})
	if row := failReport.Row("routes.reach", "debugsock"); row.Status != StatusFail {
		t.Fatalf("broken routes.reach row = %+v, want FAIL", row)
	}
	if !slices.Equal(failed, []string{"routes.reach"}) {
		t.Fatalf("OnFailure called with %v, want [routes.reach]", failed)
	}
}
