package space_backup_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"testing"

	space_backup "github.com/s4wave/spacewave/core/space/backup"
	"github.com/s4wave/spacewave/db/block"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/net/crypto"
)

// TestPassUnchangedAndIncremental publishes an index, answers unchanged
// roots with no Drive call, copies only a change, and reseals for new keys.
func TestPassUnchangedAndIncremental(t *testing.T) {
	// Publish the first index.
	ctx := t.Context()
	fx := newBackupFixture(t)
	srv := gdrivetest.New(t)
	client := newDriveClient(t, srv, nil)
	local := newLocal()
	first, err := newPass(t, fx, client, local, "a").Run(ctx, nil)
	if err != nil || first.Published == nil || first.Progress.GetPacks() == 0 {
		t.Fatalf("first pass: %v %v", first, err)
	}
	checkIndexes(t, fx, srv)

	// Answer the same roots, even at a later seqno, with no Drive call.
	calls := len(srv.Calls())
	pass := newPass(t, fx, client, local, "a")
	pass.Snapshot.World.Seqno++
	again, err := pass.Run(ctx, nil)
	if err != nil || !again.Unchanged || again.Published.GetKey() != first.Published.GetKey() || len(srv.Calls()) != calls {
		t.Fatalf("unchanged pass: %v %v, %d calls", again, err, len(srv.Calls())-calls)
	}

	// Copy only the new files of a changed World.
	fx.write(t, 3, 4)
	changed, err := newPass(t, fx, client, local, "a").Run(ctx, nil)
	if err != nil || changed.Published == nil || changed.Published.GetKey() == first.Published.GetKey() {
		t.Fatalf("changed pass: %v %v", changed, err)
	}
	if w := changed.Progress.GetWrittenBytes(); w == 0 || w >= first.Progress.GetWrittenBytes()+4*(48<<10) {
		t.Fatalf("changed pass wrote %d bytes after %d", w, first.Progress.GetWrittenBytes())
	}

	// Reseal the same roots for a new entity key, writing no pack.
	_, pub2, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pass = newPass(t, fx, client, local, "a")
	pass.Recipients = append(pass.Recipients, pub2)
	resealed, err := pass.Run(ctx, nil)
	if err != nil || resealed.Unchanged || resealed.Published == nil || resealed.Progress.GetPacks() != 0 {
		t.Fatalf("resealed pass: %v %v", resealed, err)
	}
	if n := checkIndexes(t, fx, srv); n != 3 {
		t.Fatalf("published %d indexes, want 3", n)
	}
}

// holeSource hides the large blocks of a store.
type holeSource struct {
	block.StoreOps
}

// GetStoredBlock hides the blocks of more than 16 KiB.
func (h holeSource) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	stored, err := h.StoreOps.GetStoredBlock(ctx, ref)
	if err != nil || stored == nil || len(stored.Data) > 16<<10 {
		return nil, err
	}
	return stored, nil
}

// TestPassHoles ends a pass with holes as incomplete, publishing nothing,
// then publishes once the blocks are back.
func TestPassHoles(t *testing.T) {
	// Run a pass over a source missing the file data.
	ctx := t.Context()
	fx := newBackupFixture(t)
	srv := gdrivetest.New(t)
	client := newDriveClient(t, srv, nil)
	local := newLocal()
	pass := newPass(t, fx, client, local, "a")
	pass.Source = holeSource{fx.source}
	out, err := pass.Run(ctx, nil)
	if err != nil || out.Published != nil || out.Incomplete == nil || out.Incomplete.GetHoleCount() == 0 {
		t.Fatalf("holed pass: %v %v", out, err)
	}
	if holes := out.Incomplete.GetHoles(); len(holes) == 0 || len(holes) > space_backup.MaxReportedHoles || holes[0].GetReason() != "missing" {
		t.Fatalf("holed pass reported %v", holes)
	}

	// Check no index was written.
	var indexes int
	if err := client.ListObjects(ctx, "", backupPrefix+"snapshots/", func(string, int64) error {
		indexes++
		return nil
	}); err != nil || indexes != 0 {
		t.Fatalf("holed pass wrote %d indexes: %v", indexes, err)
	}

	// Publish with the whole source.
	out, err = newPass(t, fx, client, local, "a").Run(ctx, nil)
	if err != nil || out.Published == nil {
		t.Fatalf("whole pass: %v %v", out, err)
	}
	checkIndexes(t, fx, srv)
}

// TestPassKillAfterEachCall stops a pass after each Drive call of a whole
// pass, then checks the next pass publishes a readable index.
func TestPassKillAfterEachCall(t *testing.T) {
	// Count the calls of a whole pass.
	fx := newBackupFixture(t)
	srv := gdrivetest.New(t)
	if _, err := newPass(t, fx, newDriveClient(t, srv, nil), newLocal(), "a").Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	total := len(srv.Calls())

	// Kill a pass after each call, then finish with a new process.
	for k := 1; k <= total; k++ {
		srv := gdrivetest.New(t)
		local := newLocal()
		ctx, cancel := context.WithCancel(t.Context())
		kt := &killTransport{base: srv.HTTPClient().Transport, after: int64(k), kill: cancel}
		if kt.base == nil {
			kt.base = http.DefaultTransport
		}
		_, _ = newPass(t, fx, newDriveClient(t, srv, kt), local, "a").Run(ctx, nil)
		cancel()
		out, err := newPass(t, fx, newDriveClient(t, srv, nil), local, "a").Run(t.Context(), nil)
		if err != nil || out.Published == nil {
			t.Fatalf("pass after a kill at call %d: %v %v", k, out, err)
		}
		checkIndexes(t, fx, srv)
	}
}

// TestPassDroppedUpload drops one pack upload mid-body and loses the reply
// of another, then checks the published indexes.
func TestPassDroppedUpload(t *testing.T) {
	// Fault the first two uploads.
	ctx := t.Context()
	fx := newBackupFixture(t)
	srv := gdrivetest.New(t)
	uploads := gdrivetest.OfKind(gdrivetest.KindMultipart, gdrivetest.KindResumable, gdrivetest.KindChunk)
	srv.Inject(uploads, gdrivetest.DropFault(512), gdrivetest.LostReplyFault())
	local := newLocal()
	_, _ = newPass(t, fx, newDriveClient(t, srv, nil), local, "a").Run(ctx, nil)
	if n := srv.PendingFaults(); n != 0 {
		t.Fatalf("%d faults not taken", n)
	}

	// Publish with the next pass.
	out, err := newPass(t, fx, newDriveClient(t, srv, nil), local, "a").Run(ctx, nil)
	if err != nil || out.Published == nil {
		t.Fatalf("pass after drops: %v %v", out, err)
	}
	checkIndexes(t, fx, srv)
}

// TestPassUploadLimit stops a pass at the daily upload limit, then
// publishes with the next pass.
func TestPassUploadLimit(t *testing.T) {
	// Refuse the first upload.
	ctx := t.Context()
	fx := newBackupFixture(t)
	srv := gdrivetest.New(t)
	srv.Inject(gdrivetest.OfKind(gdrivetest.KindMultipart, gdrivetest.KindResumable), gdrivetest.UploadLimitFault())
	local := newLocal()
	out, err := newPass(t, fx, newDriveClient(t, srv, nil), local, "a").Run(ctx, nil)
	if !errors.Is(err, block_store_gdrive.ErrUploadLimit) || (out != nil && out.Published != nil) {
		t.Fatalf("limited pass: %v %v", out, err)
	}

	// Publish with the next pass.
	out, err = newPass(t, fx, newDriveClient(t, srv, nil), local, "a").Run(ctx, nil)
	if err != nil || out.Published == nil {
		t.Fatalf("pass after the limit: %v %v", out, err)
	}
	checkIndexes(t, fx, srv)
}

// TestPassSwappedProofs moves one folder's proofs into another folder's
// namespace and checks the pass copies everything again instead of
// publishing an index of blocks the folder lacks.
func TestPassSwappedProofs(t *testing.T) {
	// Back up to folder a.
	ctx := t.Context()
	fx := newBackupFixture(t)
	local := newLocal()
	if out, err := newPass(t, fx, newDriveClient(t, gdrivetest.New(t), nil), local, "a").Run(ctx, nil); err != nil || out.Published == nil {
		t.Fatalf("folder a: %v %v", out, err)
	}

	// Swap folder a's rows, or only its proofs, into fresh folders.
	for _, only := range []string{"", "proofs/"} {
		dest := "b-" + only
		copyRows(t, local, "a", dest, only)
		srv := gdrivetest.New(t)
		out, err := newPass(t, fx, newDriveClient(t, srv, nil), local, dest).Run(ctx, nil)
		if err != nil || out.Published == nil || out.Progress.GetPacks() == 0 {
			t.Fatalf("swapped %q: %v %v", only, out, err)
		}
		checkIndexes(t, fx, srv)
	}
}

// copyRows copies the local rows of one destination into another's
// namespace, skipping the published row, and with only set, keeping just
// the binding and the generation rows under only.
func copyRows(t *testing.T, local kvtx.Store, from, to, only string) {
	// Read the source rows.
	ctx := t.Context()
	src, dst := space_backup.Namespace(from), space_backup.Namespace(to)
	tx, err := local.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	type row struct{ key, value []byte }
	var rows []row
	if err := tx.ScanPrefix(ctx, src, func(key, value []byte) error {
		rest := key[len(src):]
		keep := !bytes.Equal(rest, []byte("published"))
		if only != "" {
			keep = bytes.Equal(rest, []byte("binding")) || bytes.Contains(rest, []byte("/"+only))
		}
		if keep {
			rows = append(rows, row{append(bytes.Clone(dst), rest...), bytes.Clone(value)})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Write them under the other namespace.
	for _, r := range rows {
		if err := tx.Set(ctx, r.key, r.value); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
