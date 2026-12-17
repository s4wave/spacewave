package s4wave_prom_test

import (
	"context"
	"testing"
	"time"

	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_prom "github.com/s4wave/spacewave/sdk/prom"
)

// TestCreateDashboardOpAddsStarterPanels creates a Dashboard through the op
// and finds the starter panels of the Space's node target under ids that
// follow their positions.
func TestCreateDashboardOpAddsStarterPanels(t *testing.T) {
	// Start a World holding one node target.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	meta := &s4wave_prom.TargetMeta{
		Labels: &s4wave_prom.LabelSet{Labels: []*s4wave_prom.Label{{Name: "instance", Value: "forge"}, {Name: "job", Value: "node"}}},
		Scrape: &s4wave_prom.ScrapeConfig{Url: "http://127.0.0.1:9100/metrics"},
	}
	if err := s4wave_prom.CreateTarget(ctx, tb.WorldState, "prom/target/forge", meta); err != nil {
		t.Fatal(err)
	}

	// Refuse a malformed key before touching the World.
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, &s4wave_prom.CreateDashboardOp{ObjectKey: "prom/dashboard/"}, ""); err == nil {
		t.Fatal("expected a key with a trailing slash to fail")
	}

	// Create the Dashboard and read it back with its type.
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, &s4wave_prom.CreateDashboardOp{ObjectKey: "prom/dashboard/hosts", Name: "hosts"}, ""); err != nil {
		t.Fatal(err)
	}
	dash, err := s4wave_prom.ReadDashboard(ctx, tb.WorldState, "prom/dashboard/hosts")
	if err != nil {
		t.Fatal(err)
	}
	typeID, err := world_types.GetObjectType(ctx, tb.WorldState, "prom/dashboard/hosts")
	if err != nil {
		t.Fatal(err)
	}
	if typeID != s4wave_prom.DashboardTypeID {
		t.Fatalf("type = %q, want %q", typeID, s4wave_prom.DashboardTypeID)
	}

	// Expect the node starter panels in order under positional ids.
	want := s4wave_prom.StarterDashboard([]string{"node"}).GetPanels()
	if len(dash.GetPanels()) != len(want) || len(want) == 0 {
		t.Fatalf("panels = %d, want %d", len(dash.GetPanels()), len(want))
	}
	for i, p := range dash.GetPanels() {
		if p.GetTitle() != want[i].GetTitle() {
			t.Fatalf("panel %d title = %q, want %q", i, p.GetTitle(), want[i].GetTitle())
		}
	}
	if id := dash.GetPanels()[0].GetId(); id != "starter-1" {
		t.Fatalf("first panel id = %q, want starter-1", id)
	}
}

// TestSetTargetMetaOpReplacesMeta edits a target's settings through the op and
// reads the new meta, refusing an invalid scrape URL, unsorted labels, and a
// key that names no target.
func TestSetTargetMetaOpReplacesMeta(t *testing.T) {
	// Start a World holding one target.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	key := "prom/target/forge"
	if err := s4wave_prom.CreateTarget(ctx, tb.WorldState, key, &s4wave_prom.TargetMeta{
		Labels: &s4wave_prom.LabelSet{Labels: []*s4wave_prom.Label{{Name: "job", Value: "node"}}},
		Scrape: &s4wave_prom.ScrapeConfig{Url: "http://127.0.0.1:9100/metrics", IntervalMs: 15_000},
	}); err != nil {
		t.Fatal(err)
	}

	// Refuse invalid edits without touching the meta.
	bad := []*s4wave_prom.SetTargetMetaOp{
		{ObjectKey: key, Meta: &s4wave_prom.TargetMeta{Scrape: &s4wave_prom.ScrapeConfig{Url: "ftp://host/metrics"}}},
		{ObjectKey: key, Meta: &s4wave_prom.TargetMeta{Labels: &s4wave_prom.LabelSet{Labels: []*s4wave_prom.Label{{Name: "job"}, {Name: "instance"}}}}},
		{ObjectKey: "prom/target/missing", Meta: &s4wave_prom.TargetMeta{}},
	}
	for i, op := range bad {
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err == nil {
			t.Fatalf("bad edit %d applied", i)
		}
	}

	// Apply a new URL, interval, labels and retention.
	next := &s4wave_prom.TargetMeta{
		Labels:      &s4wave_prom.LabelSet{Labels: []*s4wave_prom.Label{{Name: "instance", Value: "forge"}, {Name: "job", Value: "node"}}},
		Scrape:      &s4wave_prom.ScrapeConfig{Url: "http://127.0.0.1:9200/metrics", IntervalMs: 30_000},
		RetentionMs: 7 * 86_400_000,
	}
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, &s4wave_prom.SetTargetMetaOp{ObjectKey: key, Meta: next}, ""); err != nil {
		t.Fatal(err)
	}

	// Read the stored meta back.
	got, status, err := s4wave_prom.ReadTarget(ctx, tb.WorldState, key)
	if err != nil {
		t.Fatal(err)
	}
	if !got.EqualVT(next) {
		t.Fatalf("meta = %v, want %v", got, next)
	}
	if status != nil {
		t.Fatalf("status = %v, want none", status)
	}
}

// TestSetTargetMetaOpAllowsNoURL checks that a target storing only the
// samples written to it keeps its interval without a URL.
func TestSetTargetMetaOpAllowsNoURL(t *testing.T) {
	op := &s4wave_prom.SetTargetMetaOp{
		ObjectKey: "prom/target/pushed",
		Meta:      &s4wave_prom.TargetMeta{Scrape: &s4wave_prom.ScrapeConfig{IntervalMs: 30_000}},
	}
	if err := op.Validate(); err != nil {
		t.Fatal(err)
	}
}

// TestCreateDashboardOpValidateKeys accepts the flat keys the app's create
// menu builds and the prefixed keys the CLI builds, and refuses malformed
// keys.
func TestCreateDashboardOpValidateKeys(t *testing.T) {
	// Accept flat and prefixed keys.
	for _, key := range []string{"metrics-1", "dashboard-1", "prom/dashboard/hosts"} {
		op := &s4wave_prom.CreateDashboardOp{ObjectKey: key, Name: "Metrics"}
		if err := op.Validate(); err != nil {
			t.Fatalf("key %q: %v", key, err)
		}
	}

	// Refuse empty, NUL, slash-bounded and relative keys.
	for _, key := range []string{"", "a\x00b", "/metrics-1", "metrics-1/", "prom//x", "prom/../x", ".."} {
		op := &s4wave_prom.CreateDashboardOp{ObjectKey: key}
		if err := op.Validate(); err == nil {
			t.Fatalf("key %q validated", key)
		}
	}
}

// TestCreateDashboardOpFlatKey creates a Dashboard under a flat key as the
// app's create menu does.
func TestCreateDashboardOpFlatKey(t *testing.T) {
	// Start an empty World.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)

	// Apply the create op under the flat key and read the Dashboard back.
	op := &s4wave_prom.CreateDashboardOp{ObjectKey: "metrics-1", Name: "Metrics"}
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s4wave_prom.ReadDashboard(ctx, tb.WorldState, "metrics-1"); err != nil {
		t.Fatal(err)
	}
}

// TestSetTargetMetaOpValidate refuses a missing meta, malformed target keys
// and host-less scrape URLs.
func TestSetTargetMetaOpValidate(t *testing.T) {
	// Refuse each malformed op.
	meta := &s4wave_prom.TargetMeta{Scrape: &s4wave_prom.ScrapeConfig{Url: "http://forge:9100/metrics"}}
	bad := map[string]*s4wave_prom.SetTargetMetaOp{
		"nil meta":        {ObjectKey: "prom/target/forge"},
		"bare prefix":     {ObjectKey: "prom/target/", Meta: meta},
		"nested id":       {ObjectKey: "prom/target/a/b", Meta: meta},
		"nul id":          {ObjectKey: "prom/target/a\x00", Meta: meta},
		"other prefix":    {ObjectKey: "prom/targets/forge", Meta: meta},
		"host-less http":  {ObjectKey: "prom/target/forge", Meta: &s4wave_prom.TargetMeta{Scrape: &s4wave_prom.ScrapeConfig{Url: "http:///metrics"}}},
		"host-less https": {ObjectKey: "prom/target/forge", Meta: &s4wave_prom.TargetMeta{Scrape: &s4wave_prom.ScrapeConfig{Url: "https:/metrics"}}},
	}
	for name, op := range bad {
		if err := op.Validate(); err == nil {
			t.Fatalf("%s validated", name)
		}
	}

	// Accept a well-formed op and the device source.
	good := []*s4wave_prom.SetTargetMetaOp{
		{ObjectKey: "prom/target/forge", Meta: meta},
		{ObjectKey: "prom/target/forge", Meta: &s4wave_prom.TargetMeta{Scrape: &s4wave_prom.ScrapeConfig{Url: s4wave_prom.DeviceMetricsURL}}},
	}
	for i, op := range good {
		if err := op.Validate(); err != nil {
			t.Fatalf("good op %d: %v", i, err)
		}
	}
}
