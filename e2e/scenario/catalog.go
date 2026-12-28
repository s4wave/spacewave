package scenario

import (
	"context"
	"path"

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

// RunFiltered executes scenarios selected by opts.Tags or opts.Patterns in
// declaration order, invoking opts.OnFailure on any non-skip failure.
func (r *Registry) RunFiltered(ctx context.Context, rt runtime.Runtime, opts RunOptions) Report {
	// Snapshot the catalog and build initial NOT RUN report rows.
	scenarios := r.All()
	selectedScenarios := make([]Scenario, 0, len(scenarios))
	report := Report{Rows: make([]Row, len(scenarios))}
	for index, s := range scenarios {
		report.Rows[index] = Row{
			Scenario: s.Name,
			Runtime:  rt.Name(),
			Status:   StatusNotRun,
			Reason:   "not selected",
		}
		if matchesSelection(s, opts) {
			selectedScenarios = append(selectedScenarios, s)
		}
	}

	// Execute selected scenarios with declared session boundaries and failure hooks.
	for _, s := range selectedScenarios {
		row := Row{Scenario: s.Name, Runtime: rt.Name()}
		if s.Session != runtime.SessionAny {
			if err := rt.ResetSession(s.Session); err != nil {
				if runtime.IsUnsupported(err) {
					row.Status = StatusSkip
					row.Reason = runtime.SkipReason(err)
				} else {
					row.Status = StatusFail
					row.Reason = errors.Wrapf(err, "reset %s", s.Session).Error()
					if opts.OnFailure != nil {
						opts.OnFailure(s.Name, err)
					}
				}
				report.setRow(row)
				continue
			}
		}

		// Record pass, skip, or fail and trigger artifact capture on real failures.
		if err := s.Run(ctx, rt); err != nil {
			if runtime.IsUnsupported(err) {
				row.Status = StatusSkip
				row.Reason = runtime.SkipReason(err)
			} else {
				row.Status = StatusFail
				row.Reason = err.Error()
				if opts.OnFailure != nil {
					opts.OnFailure(s.Name, err)
				}
			}
			report.setRow(row)
			continue
		}
		row.Status = StatusPass
		report.setRow(row)
	}
	return report
}
