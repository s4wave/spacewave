package cdn_writer_world

import (
	"errors"
	"testing"

	cdn_writer "github.com/s4wave/spacewave/core/cdn/hosting/writer"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/sirupsen/logrus"
)

// TestCdnSpaceOpRefusals pins that the CDN Space operations refuse a commit to
// an unrecorded Space and an operation with no Space as a
// *world.OpRefusedError, and that the sentinel the HTTP writer maps survives.
func TestCdnSpaceOpRefusals(t *testing.T) {
	// Start a World over the storage testbed.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := hydra_testbed.NewTestbed(ctx, le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	wtb, err := world_testbed.NewTestbed(tb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	defer wtb.Release()

	// Commit to a Space the store does not record.
	store := NewStore(wtb.Engine, wtb.Volume.GetPeerID())
	_, err = store.Commit(ctx, &cdn_writer.Commit{SpaceID: "unrecorded"})
	if !world.IsOpRefusedError(err) || !errors.Is(err, cdn_writer.ErrSpaceUnknown) {
		t.Fatalf("commit to an unknown Space: %v, want a refusal wrapping ErrSpaceUnknown", err)
	}

	// An operation naming no Space is refused by its validation.
	if err := (&CommitCdnSpaceOp{}).Validate(); !world.IsOpRefusedError(err) {
		t.Fatalf("commit with no Space: %v, want a refusal", err)
	}
	if err := (&ImportCdnSpaceOp{}).Validate(); !world.IsOpRefusedError(err) {
		t.Fatalf("import with no Space: %v, want a refusal", err)
	}
}
