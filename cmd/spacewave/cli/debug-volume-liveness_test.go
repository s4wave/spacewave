//go:build !js

package spacewave_cli

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/net/hash"
)

// TestAuditFieldsGitIDs checks that the audit table sets an absent Git
// object ID apart from an absent block.
func TestAuditFieldsGitIDs(t *testing.T) {
	// Build an audit with one absent block and one absent Git ID.
	blk := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_BLAKE3, make([]byte, 32)))
	gitID := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA1, make([]byte, 20)))
	root := block_gc.FrontRoot{BucketID: "b", Name: "n"}
	res := block_gc.AuditResult{Mark: &block_gc.Mark{
		Absent:      2,
		AbsentRefs:  []*block.BlockRef{blk, gitID},
		AbsentRoots: []block_gc.FrontRoot{root, root},
	}}

	// Read the labels back.
	got := make(map[string]string)
	for _, f := range auditFields("v", res) {
		got[f[0]] = f[1]
	}
	if got["Absent under root"] != blk.MarshalString()+" b n" {
		t.Fatalf("absent block row %q, want the block under its root", got["Absent under root"])
	}
	if got["Absent Git ID under root"] != gitID.MarshalString()+" b n" {
		t.Fatalf("absent Git ID row %q, want the Git ID under its root", got["Absent Git ID under root"])
	}
	if n := got["Absent under a live root, Git IDs no block is stored under"]; n != "1" {
		t.Fatalf("Git ID count %q, want 1", n)
	}
}
