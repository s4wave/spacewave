package space_backup_test

import (
	"bytes"
	"context"
	"testing"

	space_backup "github.com/s4wave/spacewave/core/space/backup"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	"github.com/s4wave/spacewave/db/kvtx"
)

// shortLists serves a store's blocks with every recorded list empty, as an old
// list that lacks its block's children is.
type shortLists struct {
	block.StoreOps
}

// GetStoredBlock returns the block with an empty recorded list.
func (s shortLists) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	stored, err := s.StoreOps.GetStoredBlock(ctx, ref)
	if err != nil || stored == nil {
		return nil, err
	}
	return &block.StoredBlock{Data: stored.Data, RefsSource: block.RefsAsserted}, nil
}

// TestPassReadsUntypedChildren backs up an object of a type the backup does not
// know from a store whose lists lack every child. The published index must name
// no block its packs lack, and proofs from a pass that followed the lists must
// not hide what it skipped.
func TestPassReadsUntypedChildren(t *testing.T) {
	// Back up the UnixFS object without its type.
	ctx := t.Context()
	fx := newBackupFixture(t)
	srv := gdrivetest.New(t)
	client := newDriveClient(t, srv, nil)
	local := newLocal()
	untyped := func(destination string) *space_backup.Pass {
		pass := newPass(t, fx, client, local, destination)
		pass.Source, pass.RootTypes = shortLists{fx.source}, packcopy_world.RootTypes{}
		return pass
	}
	first, err := untyped("a").Run(ctx, nil)
	if err != nil || first.Published == nil {
		t.Fatalf("first pass: %v %v", first, err)
	}
	checkIndexes(t, fx, srv)

	// Rerun over the same packs with the proofs of an older pass. It walks the
	// blocks again and uploads none of them.
	copyRows(t, local, "a", "b", "")
	markProofs(t, local, "b", 1)
	again, err := untyped("b").Run(ctx, nil)
	if err != nil || again.Published == nil {
		t.Fatalf("pass over old proofs: %v %v", again, err)
	}
	if got, want := again.Progress.GetProven(), first.Progress.GetProven(); got != want || again.Progress.GetPacks() != 0 {
		t.Fatalf("pass over old proofs proved %d of %d blocks and wrote %d packs", got, want, again.Progress.GetPacks())
	}
	checkIndexes(t, fx, srv)

	// A third pass trusts the proofs that one replaced.
	copyRows(t, local, "b", "c", "")
	trusted, err := untyped("c").Run(ctx, nil)
	if err != nil || trusted.Published == nil || trusted.Progress.GetProven() != 0 {
		t.Fatalf("pass over new proofs: %v %v", trusted, err)
	}
}

// TestPassRereadsOlderIndex checks that a pass takes an index of older rules, which
// may lack a child, for no proof that the backup is up to date.
func TestPassRereadsOlderIndex(t *testing.T) {
	// Publish an index, then mark it as one from before proof stamps.
	ctx := t.Context()
	fx := newBackupFixture(t)
	client := newDriveClient(t, gdrivetest.New(t), nil)
	local := newLocal()
	first, err := newPass(t, fx, client, local, "a").Run(ctx, nil)
	if err != nil || first.Published == nil {
		t.Fatalf("first pass: %v %v", first, err)
	}
	old := first.Published.CloneVT()
	old.ProofStamp = 0
	row, err := old.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := local.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := tx.Set(ctx, append(space_backup.Namespace("a"), "published"...), row); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// The next pass walks and publishes, and the one after is up to date.
	for _, unchanged := range []bool{false, true} {
		out, err := newPass(t, fx, client, local, "a").Run(ctx, nil)
		if err != nil || out.Published == nil || out.Unchanged != unchanged {
			t.Fatalf("pass = %+v, %v, want unchanged %t", out, err, unchanged)
		}
	}
}

// markProofs sets the value of every proof of a destination.
func markProofs(t *testing.T, local kvtx.Store, destination string, stamp byte) {
	// Find the proofs.
	t.Helper()
	ctx := t.Context()
	tx, err := local.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	var keys [][]byte
	if err := tx.ScanPrefixKeys(ctx, space_backup.Namespace(destination), func(key []byte) error {
		if bytes.Contains(key, []byte("/proofs/")) {
			keys = append(keys, bytes.Clone(key))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(keys) == 0 {
		t.Fatal("no proofs to mark")
	}

	// Mark them.
	for _, key := range keys {
		if err := tx.Set(ctx, key, []byte{stamp}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// _ checks the copy reads shortLists.
var _ packcopy.Source = shortLists{}
