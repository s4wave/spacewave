// Package scenario owns the compile-time catalog of cross-runtime user flows.
package scenario

import (
	"context"
	"slices"
	"strings"

	"github.com/s4wave/spacewave/e2e/runtime"
)

// Status is the result state for one scenario and runtime pair.
type Status string

const (
	// StatusPass marks a selected scenario that completed successfully.
	StatusPass Status = "PASS"
	// StatusFail marks a selected scenario that failed in the runtime.
	StatusFail Status = "FAIL"
	// StatusSkip marks a selected scenario that the runtime cannot support.
	StatusSkip Status = "SKIP"
	// StatusNotRun marks a scenario that was filtered out by tags.
	StatusNotRun Status = "NOT RUN"
)

// Registry validates and owns an explicit scenario catalog.
type Registry struct {
	scenarios []Scenario
}

// NewRegistry constructs a scenario registry from an explicit catalog.
func NewRegistry(scenarios ...Scenario) *Registry {
	// Track names while copying the validated scenario catalog.
	seen := make(map[string]struct{}, len(scenarios))
	out := make([]Scenario, len(scenarios))
	for index, s := range scenarios {
		if s.Name == "" {
			panic("scenario name is required")
		}
		if s.Run == nil {
			panic("scenario run function is required: " + s.Name)
		}
		if !s.Session.Valid() {
			panic("invalid session requirement for scenario " + s.Name + ": " + string(s.Session))
		}
		if len(s.Tags) == 0 {
			panic("scenario tags are required: " + s.Name)
		}
		if _, ok := seen[s.Name]; ok {
			panic("duplicate scenario registration: " + s.Name)
		}
		seen[s.Name] = struct{}{}

		// Clone tags so later caller mutations cannot alter the registry.
		s.Tags = slices.Clone(s.Tags)
		out[index] = s
	}
	return &Registry{scenarios: out}
}

// All returns the registry scenarios in declaration order.
func (r *Registry) All() []Scenario {
	out := make([]Scenario, len(r.scenarios))
	copy(out, r.scenarios)
	for i := range out {
		out[i].Tags = slices.Clone(out[i].Tags)
	}
	return out
}

// ParseTags splits a comma-separated tag selector and removes duplicates.
func ParseTags(raw string) []string {
	// Track tags already accepted from the selector.
	seen := make(map[string]struct{})
	var tags []string

	// Normalize non-empty tags and discard duplicates.
	for tag := range strings.SplitSeq(raw, ",") {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		tags = append(tags, tag)
	}

	// Sort tags for stable selector behavior.
	slices.Sort(tags)
	return tags
}

func selected(s Scenario, tags []string) bool {
	// Match all scenarios when no tag selector is given.
	if len(tags) == 0 {
		return true
	}

	// Index scenario tags so selector matching runs in constant time per tag.
	tagSet := make(map[string]struct{}, len(s.Tags))
	for _, tag := range s.Tags {
		tagSet[tag] = struct{}{}
	}
	for _, want := range tags {
		if _, ok := tagSet[want]; ok {
			return true
		}
	}
	return false
}

// Run executes the scenarios that carry one of tags in declaration order and
// emits NOT RUN rows for the rest. Declared session boundaries reset only the
// scenario that owns them. Warm scenarios inherit the current runtime state.
func (r *Registry) Run(ctx context.Context, rt runtime.Runtime, tags []string) Report {
	return r.RunFiltered(ctx, rt, RunOptions{Tags: tags})
}
