//go:build !js

package spacewave_cli

import (
	"strings"
	"testing"

	world_block "github.com/s4wave/spacewave/db/world/block"
)

// TestRollbackPlanVerdict checks coverage and undo data for the interval (1, 4].
func TestRollbackPlanVerdict(t *testing.T) {
	// Use a reversible rename for each fully recorded sequence.
	type batch = world_block.ChangeLogEntry
	entry := func(seq uint64) *batch {
		return &batch{Seqno: seq, TotalSize: 1, Changes: []*world_block.WorldChange{{
			ChangeType: world_block.WorldChangeType_WorldChange_OBJECT_RENAME, Key: "old", NewKey: "new",
		}}}
	}

	// Break one property at a time in the oldest batch.
	short, missing, partial, rebuilt := entry(2), entry(2), entry(2), entry(2)
	short.TotalSize = 2
	missing.Changes[0].NewKey = ""
	partial.Changes[0].ChangeType = world_block.WorldChangeType_WorldChange_OBJECT_INC_REV
	rebuilt.Changes[0] = &world_block.WorldChange{
		ChangeType: world_block.WorldChangeType_WorldChange_OBJECT_REBUILD,
		Key:        "rebuilt",
		ObjectRev:  3,
	}

	// Check the verdict text shown to the operator.
	for _, tc := range []struct {
		name    string
		entries []*batch
		limit   uint64
		want    string
	}{
		{"off", nil, 0, "no recorded entries"},
		{"advanced", []*batch{entry(5)}, 0, "World advanced"},
		{"missing head", []*batch{entry(3), entry(2)}, 0, "incomplete history at seqno 4"},
		{"gap", []*batch{entry(4), entry(2)}, 0, "incomplete history at seqno 3"},
		{"duplicate", []*batch{entry(4), entry(4), entry(2)}, 0, "incomplete history at seqno 3"},
		{"expired", []*batch{entry(4), entry(3)}, 0, "incomplete history at seqno 2"},
		{"boundary", []*batch{entry(4), entry(3), {Seqno: 2}}, 0, "incomplete history at seqno 2"},
		{"short batch", []*batch{entry(4), entry(3), short}, 0, "incomplete history at seqno 2"},
		{"limited", []*batch{entry(4), entry(3)}, 2, "stopped at --limit"},
		{"missing undo", []*batch{entry(4), entry(3), missing}, 0, "insufficient undo"},
		{"partial undo", []*batch{entry(4), entry(3), partial}, 0, "insufficient undo"},
		{"rebuilt root", []*batch{entry(4), entry(3), rebuilt}, 0, "insufficient undo"},
		{"exact limit", []*batch{entry(4), entry(3), entry(2)}, 3, "carry complete payload"},
		{"unlimited", []*batch{entry(4), entry(3), entry(2)}, 0, "carry complete payload"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := summarizeRollbackPlan(tc.entries, 4, 1, tc.limit).result
			if !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	// Verify rebuilt roots report partial status rather than missing undo data.
	if got := changeLogEntryUndoDataStatus(rebuilt); got != "partial" {
		t.Fatalf("rebuilt entry undo status = %q, want partial", got)
	}
	stats := summarizeRollbackPlan([]*batch{entry(4), entry(3), rebuilt}, 4, 1, 0)
	if stats.partial != 1 || stats.missing != 0 || stats.complete != 2 {
		t.Fatalf("rebuilt rollback stats = %+v, want complete=2 partial=1 missing=0", stats)
	}
}
