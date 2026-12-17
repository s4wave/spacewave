//go:build !js

package spacewave_cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/net/hash"
)

// behindWalkResult returns the partial result of a walk that stayed behind in
// its check phase after the counts, with the lagging and the last finished
// block.
func behindWalkResult() (res *block_gc.WalkResult, lagging, after *block.BlockRef) {
	// Name the two blocks and the counts the walk completed.
	lagging = block.NewBlockRef(hash.NewHash(hash.HashType_HashType_BLAKE3, bytes.Repeat([]byte{2}, 32)))
	after = block.NewBlockRef(hash.NewHash(hash.HashType_HashType_BLAKE3, bytes.Repeat([]byte{1}, 32)))
	res = &block_gc.WalkResult{
		Counts:  &block_gc.WalkCounts{Roots: 5, Lists: 7, Edges: 11, Checked: 3},
		Started: time.Unix(1700000000, 0),
		Behind:  &block_gc.WalkBehind{Phase: block_gc.WalkPhase_WALK_PHASE_CHECK, Block: lagging, After: after},
	}
	return res, lagging, after
}

// TestAuditWalkFieldsBehind checks that the field table of a walk that stayed
// behind holds its partial counts, the phase, and the lagging and last
// finished blocks, and that a complete walk has no such rows.
func TestAuditWalkFieldsBehind(t *testing.T) {
	// Read the rows of a partial result back by label.
	res, lagging, after := behindWalkResult()
	got := make(map[string]string)
	for _, f := range auditWalkFields("v", res) {
		got[f[0]] = f[1]
	}
	for label, want := range map[string]string{
		"Roots":                         "5",
		"Child lists":                   "7",
		"Edges":                         "11",
		"Checked blocks":                "3",
		"Walk stayed behind in phase":   block_gc.WalkPhase_WALK_PHASE_CHECK.String(),
		"Lagging block":                 lagging.MarshalString(),
		"Last block finished before it": after.MarshalString(),
		"Lagging block is wide":         "false",
	} {
		if got[label] != want {
			t.Errorf("row %q = %q, want %q", label, got[label], want)
		}
	}

	// A complete walk names no lagging slice.
	res.Behind = nil
	for _, f := range auditWalkFields("v", res) {
		if f[0] == "Lagging block" || f[0] == "Walk stayed behind in phase" {
			t.Fatalf("complete walk has row %q", f[0])
		}
	}
}

// TestReportAuditWalkBehind checks that a walk ending with ErrWalkBehind
// prints its partial table and still returns the error, so the command exits
// non-zero, and that other errors print nothing.
func TestReportAuditWalkBehind(t *testing.T) {
	// Report a partial result with the wrapped error the walk returns.
	res, lagging, _ := behindWalkResult()
	behind := errors.Wrap(block_gc.ErrWalkBehind, "256 views past 65536 entries")
	var out bytes.Buffer
	err := reportAuditWalk(&out, "vol.s4db", res, behind)
	if !errors.Is(err, block_gc.ErrWalkBehind) {
		t.Fatalf("report returned %v, want ErrWalkBehind", err)
	}
	for _, want := range []string{"Volume:", "vol.s4db", "Checked blocks:", "Walk stayed behind in phase:", "Lagging block:", lagging.MarshalString()} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}

	// Another error prints nothing, even with a result.
	out.Reset()
	other := errors.New("scratch is taken")
	if err := reportAuditWalk(&out, "vol.s4db", res, other); err != other || out.Len() != 0 {
		t.Fatalf("other error: returned %v and printed %q, want it alone", err, out.String())
	}

	// A walk behind with no result prints nothing either.
	if err := reportAuditWalk(&out, "vol.s4db", nil, behind); !errors.Is(err, block_gc.ErrWalkBehind) || out.Len() != 0 {
		t.Fatalf("behind without result: returned %v and printed %q", err, out.String())
	}

	// A complete walk prints its table and returns nil.
	res.Behind = nil
	if err := reportAuditWalk(&out, "vol.s4db", res, nil); err != nil || !strings.Contains(out.String(), "Checked blocks:") {
		t.Fatalf("complete walk: returned %v and printed %q", err, out.String())
	}
}
