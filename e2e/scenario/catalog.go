package scenario

import (
	"context"
	"path"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/e2e/runtime"
)

// CatalogScenarios returns the full cross-runtime check catalog exposed by
// spacewave-debug check: public route reachability, quickstart Space creation,
// Drive upload + reload persistence, and the full Drive scenario suite.
func CatalogScenarios() []Scenario {
	// Prepend the core verification catalog ahead of the existing Drive scenarios.
	catalog := []Scenario{
		{
			Name:    "routes.reach",
			Tags:    []string{"routes", "smoke"},
			Session: runtime.SessionAny,
			Run:     routesReach,
		},
		{
			Name:    "quickstart.create.drive",
			Tags:    []string{"quickstart", "quickstart.create", "drive"},
			Session: runtime.SessionAny,
			Run:     quickstartCreate("drive", "/quickstart/drive", starterFile),
		},
		{
			Name:    "quickstart.create.canvas",
			Tags:    []string{"quickstart", "quickstart.create", "canvas"},
			Session: runtime.SessionAny,
			Run:     quickstartCreate("canvas", "/quickstart/canvas", ""),
		},
		{
			Name:    "drive.upload.reload",
			Tags:    []string{"drive", "upload", "reload"},
			Session: runtime.SessionAny,
			Run:     driveUploadReload,
		},
	}
	return append(catalog, DriveScenarios()...)
}

// routesReach verifies core public and entry routes render visible content and
// match their expected paths without runtime errors.
func routesReach(_ context.Context, rt runtime.Runtime) error {
	// Walk each public surface route and confirm visible rendering.
	routes := []struct {
		route string
		text  string
	}{
		{"/", "Spacewave"},
		{"/pricing", "Pricing"},
		{"/download", "Download"},
		{"/login", "Sign in"},
	}
	for _, check := range routes {
		if err := rt.OpenRoute(check.route); err != nil {
			return errors.Wrapf(err, "open route %s", check.route)
		}
		if err := rt.ExpectRoute(check.route); err != nil {
			return errors.Wrapf(err, "expect route %s", check.route)
		}
		if err := rt.ExpectVisible(check.text); err != nil {
			return errors.Wrapf(err, "visible text on %s", check.route)
		}
	}
	return nil
}

// quickstartCreate exercises one /quickstart/<kind> Space creation flow and
// confirms navigation into a live /u/ session route.
func quickstartCreate(kind string, route string, expectText string) func(context.Context, runtime.Runtime) error {
	return func(_ context.Context, rt runtime.Runtime) error {
		// Navigate to the quickstart route and await runtime readiness.
		if err := rt.OpenRoute(route); err != nil {
			return errors.Wrapf(err, "open quickstart %s", kind)
		}
		if kind == "drive" {
			if err := rt.WaitForEvent(runtime.EventDriveReady); err != nil {
				return errors.Wrap(err, "wait for drive ready")
			}
		} else {
			if err := rt.WaitForEvent(runtime.EventContentReady); err != nil {
				return errors.Wrapf(err, "wait for %s content ready", kind)
			}
		}

		// Confirm optional starter text and resolved /u/ session URL.
		if expectText != "" {
			if err := rt.ExpectVisible(expectText); err != nil {
				return errors.Wrapf(err, "expect %q", expectText)
			}
		}
		return rt.ExpectRoute("/u/")
	}
}

// driveUploadReload uploads an in-memory file into Drive, reloads the page, and
// confirms the uploaded file persists after reload.
func driveUploadReload(_ context.Context, rt runtime.Runtime) error {
	// Upload a fresh fixture file into the active Drive.
	const uploadName = "e2e-upload-reload.txt"
	if err := driveUploadFile(rt, uploadName); err != nil {
		return errors.Wrap(err, "upload file")
	}

	// Reload the active tab and verify the uploaded file survives reload.
	if err := rt.ReloadPage(); err != nil {
		return errors.Wrap(err, "reload page")
	}
	if err := rt.WaitForEvent(runtime.EventAppReady); err != nil {
		return errors.Wrap(err, "app ready after reload")
	}
	if err := rt.WaitForEvent(runtime.EventDriveReady); err != nil {
		return errors.Wrap(err, "drive ready after reload")
	}
	return rt.ExpectVisible(uploadName)
}

// RunOptions configures filtered scenario execution with an optional failure callback.
type RunOptions struct {
	// Tags selects scenarios containing at least one tag when non-empty.
	Tags []string
	// Patterns selects scenarios whose Name matches any glob pattern (e.g. "quickstart.create.*").
	Patterns []string
	// OnFailure runs whenever a scenario fails (before moving to the next), e.g. to write artifacts.
	OnFailure func(scenarioName string, err error)
}

// matchesSelection reports whether s matches the configured tags and name globs.
func matchesSelection(s Scenario, opts RunOptions) bool {
	// Match all scenarios when neither tags nor name patterns were requested.
	if len(opts.Tags) == 0 && len(opts.Patterns) == 0 {
		return true
	}
	if len(opts.Tags) > 0 && selected(s, opts.Tags) {
		return true
	}
	tagSet := make(map[string]struct{}, len(s.Tags))
	for _, tag := range s.Tags {
		tagSet[tag] = struct{}{}
	}
	for _, pat := range opts.Patterns {
		if pat == s.Name {
			return true
		}
		if ok, err := path.Match(pat, s.Name); err == nil && ok {
			return true
		}
		if _, ok := tagSet[pat]; ok {
			return true
		}
	}
	return false
}

// CheckSelection returns an error when a tag or name pattern in opts selects no
// scenario, so a mistyped selector does not pass as an empty run.
func (r *Registry) CheckSelection(opts RunOptions) error {
	// Require each tag to belong to a scenario.
	tags := make(map[string]struct{})
	for _, s := range r.scenarios {
		for _, tag := range s.Tags {
			tags[tag] = struct{}{}
		}
	}
	for _, tag := range opts.Tags {
		if _, ok := tags[tag]; !ok {
			return errors.Errorf("no scenario has tag %q", tag)
		}
	}

	// Require each pattern to be well formed and to select a scenario.
	for _, pattern := range opts.Patterns {
		if r.matchesPattern(pattern) {
			continue
		}
		if _, err := path.Match(pattern, ""); err != nil {
			return errors.Wrapf(err, "scenario pattern %q", pattern)
		}
		return errors.Errorf("no scenario matches %q", pattern)
	}
	return nil
}

// matchesPattern reports whether pattern selects at least one scenario.
func (r *Registry) matchesPattern(pattern string) bool {
	opts := RunOptions{Patterns: []string{pattern}}
	return slices.ContainsFunc(r.scenarios, func(s Scenario) bool { return matchesSelection(s, opts) })
}

// RunFiltered executes scenarios selected by opts.Tags or opts.Patterns in
// declaration order, invoking opts.OnFailure on any non-skip failure. Once ctx
// ends, it fails the remaining selected scenarios without starting them.
func (r *Registry) RunFiltered(ctx context.Context, rt runtime.Runtime, opts RunOptions) Report {
	// Run each selected scenario and record why the others did not run.
	report := Report{Rows: make([]Row, 0, len(r.scenarios))}
	for _, s := range r.All() {
		row := Row{Scenario: s.Name, Runtime: rt.Name(), Status: StatusNotRun, Reason: "not selected"}
		if matchesSelection(s, opts) {
			row.Status, row.Reason = runScenario(ctx, rt, s, opts.OnFailure)
		}
		report.Rows = append(report.Rows, row)
	}
	return report
}

// runScenario applies the session boundary of s, runs it, and returns its
// outcome and the reason for a skip or failure. It calls onFailure, when set,
// with the cause of a failure the runtime can still be inspected for.
func runScenario(
	ctx context.Context,
	rt runtime.Runtime,
	s Scenario,
	onFailure func(scenarioName string, err error),
) (Status, string) {
	// A canceled run starts nothing more.
	if err := ctx.Err(); err != nil {
		return StatusFail, err.Error()
	}

	// Reset the declared session boundary, then run the scenario.
	var err error
	if s.Session != runtime.SessionAny {
		err = errors.Wrapf(rt.ResetSession(s.Session), "reset %s", s.Session)
	}
	if err == nil {
		err = s.Run(ctx, rt)
	}

	// Classify the result.
	if err == nil {
		return StatusPass, ""
	}
	if runtime.IsUnsupported(err) {
		return StatusSkip, runtime.SkipReason(err)
	}
	if onFailure != nil {
		onFailure(s.Name, err)
	}
	return StatusFail, err.Error()
}
