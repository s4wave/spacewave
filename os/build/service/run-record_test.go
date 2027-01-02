package os_build_service

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
)

// beforeWriteEngine calls before once, ahead of its first write transaction.
type beforeWriteEngine struct {
	world.Engine
	before func()
}

// NewTransaction opens a transaction on the wrapped engine.
func (e *beforeWriteEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	// Let the other writer commit first.
	if before := e.before; write && before != nil {
		e.before = nil
		before()
	}
	return e.Engine.NewTransaction(ctx, write)
}

// TestRunRecordUpdatesKeepAConcurrentCancellation requires a run record update
// to keep a cancellation stored after the update first read the record.
func TestRunRecordUpdatesKeepAConcurrentCancellation(t *testing.T) {
	// Open the child Space World that holds the records.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	now := time.Unix(1700000000, 0)

	for name, update := range map[string]func(engine world.Engine, runID string) error{
		"graph audit": func(engine world.Engine, runID string) error {
			return persistBuildRunGraphAuditVerified(ctx, engine, runID, "parent")
		},
		"failure": func(engine world.Engine, runID string) error {
			return persistBuildRunFailed(ctx, engine, runID, "parent", "compile failed", now)
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Store the record of a running build.
			runID := "run-" + name[:5]
			if err := storeBuildRunRecord(ctx, tb.Engine, &BuildRunRecord{RunId: runID, ParentSpaceId: "parent"}); err != nil {
				t.Fatal(err)
			}

			// Cancel the run just before the update opens its write transaction.
			engine := &beforeWriteEngine{Engine: tb.Engine, before: func() {
				if err := persistBuildRunCanceled(ctx, tb.Engine, runID, "parent", "stop", now); err != nil {
					t.Error(err)
				}
			}}
			if err := update(engine, runID); err != nil {
				t.Fatal(err)
			}

			// Require the cancellation to remain the run's outcome.
			rec, err := loadBuildRunRecord(ctx, tb.WorldState, runID, "parent", "")
			if err != nil {
				t.Fatal(err)
			}
			if !rec.GetCanceled() || rec.GetCancelReason() != "stop" || rec.GetFailed() {
				t.Errorf("canceled=%v reason=%q failed=%v, want the cancellation", rec.GetCanceled(), rec.GetCancelReason(), rec.GetFailed())
			}
		})
	}
}
