package measurecache

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
)

// TestEdgesOnlyWithParentIndex verifies that a cached block without refs takes
// its children from edges only when an index leads with parent, so a lookup
// never scans Step 0's (child, parent) keyed table.
func TestEdgesOnlyWithParentIndex(t *testing.T) {
	ctx := t.Context()
	childData := []byte("child")
	childRef, err := block.BuildBlockRef(childData, nil)
	if err != nil {
		t.Fatal(err)
	}
	parentData := []byte("parent")
	parentRef, err := block.BuildBlockRef(parentData, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		index string
		want  block.RefsSource
	}{
		{name: "no index", want: block.RefsUnknown},
		{name: "parent index", index: "CREATE INDEX edges_parent ON edges(parent)", want: block.RefsListed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Write Step 0's schema with the parent cached without refs.
			path := filepath.Join(t.TempDir(), "measure.db")
			st, err := store_kvtx_sqlite.Open(ctx, path, "scratch")
			if err != nil {
				t.Fatal(err)
			}
			db := st.GetDB()
			for _, q := range []string{
				"CREATE TABLE edges(child TEXT NOT NULL, parent TEXT NOT NULL, PRIMARY KEY(child, parent))",
				"CREATE TABLE cache(ref TEXT PRIMARY KEY, data BLOB NOT NULL)",
				tc.index,
			} {
				if q == "" {
					continue
				}
				if _, err := db.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			obj, err := block.EncodeBlockObject(parentData, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "INSERT INTO cache(ref, data) VALUES(?, ?)", parentRef.MarshalString(), obj); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "INSERT INTO edges(child, parent) VALUES(?, ?)", childRef.MarshalString(), parentRef.MarshalString()); err != nil {
				t.Fatal(err)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}

			// Read the parent back through the source.
			src, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			if got := src.EdgesByParent(); got != (tc.index != "") {
				t.Fatalf("EdgesByParent = %v", got)
			}
			stored, err := src.GetStoredBlock(ctx, parentRef)
			if err != nil || stored == nil {
				t.Fatalf("GetStoredBlock: %v %v", stored, err)
			}
			if stored.RefsSource != tc.want {
				t.Fatalf("RefsSource = %v, want %v", stored.RefsSource, tc.want)
			}
			if tc.want == block.RefsListed && (len(stored.Refs) != 1 || !stored.Refs[0].EqualsRef(childRef)) {
				t.Fatalf("Refs = %v, want the child", stored.Refs)
			}
		})
	}
}

// TestWriteThroughBatchAndReadOnly verifies that a writable measure cache
// serves newly written blocks immediately before flush, persists them in
// batched SQLite commits across reopen, supports batched reads, and refuses
// writes to a read-only cache file.
func TestWriteThroughBatchAndReadOnly(t *testing.T) {
	// Prepare test blocks.
	ctx := t.Context()
	dataA := []byte("alpha-block-payload")
	refA, err := block.BuildBlockRef(dataA, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataB := []byte("beta-block-payload")
	refB, err := block.BuildBlockRef(dataB, nil)
	if err != nil {
		t.Fatal(err)
	}
	missingRef, err := block.BuildBlockRef([]byte("not-stored"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Write blocks through OpenWritable and confirm immediate read before flush.
	path := filepath.Join(t.TempDir(), "measure.db")
	wsrc, err := OpenWritable(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if !wsrc.Writable() {
		t.Fatal("Writable() = false, want true")
	}
	if err := wsrc.PutStoredBlock(refA, &block.StoredBlock{Data: dataA}); err != nil {
		t.Fatal(err)
	}
	if err := wsrc.PutStoredBlock(refB, &block.StoredBlock{Data: dataB}); err != nil {
		t.Fatal(err)
	}
	gotA, err := wsrc.GetStoredBlock(ctx, refA)
	if err != nil || gotA == nil || !bytes.Equal(gotA.Data, dataA) {
		t.Fatalf("pending GetStoredBlock(A) = %v, %v", gotA, err)
	}
	if err := wsrc.Close(); err != nil {
		t.Fatal(err)
	}
	if wsrc.Written() != 2 {
		t.Fatalf("Written() = %d, want 2", wsrc.Written())
	}

	// Reopen read-only and verify batched reads find both persisted blocks.
	rsrc, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rsrc.Close()
	if rsrc.Writable() {
		t.Fatal("Open().Writable() = true, want false")
	}
	var got [3]*block.StoredBlock
	refs := []*block.BlockRef{refA, missingRef, refB}
	if err := rsrc.GetStoredBlockBatch(ctx, refs, func(i int, stored *block.StoredBlock, err error) error {
		if err != nil {
			return err
		}
		got[i] = stored
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got[0] == nil || !bytes.Equal(got[0].Data, dataA) {
		t.Fatalf("batch[0] = %v, want dataA", got[0])
	}
	if got[1] != nil {
		t.Fatalf("batch[1] = %v, want nil for missing", got[1])
	}
	if got[2] == nil || !bytes.Equal(got[2].Data, dataB) {
		t.Fatalf("batch[2] = %v, want dataB", got[2])
	}

	// PutStoredBlock on a read-only cache must be a no-op.
	if err := rsrc.PutStoredBlock(missingRef, &block.StoredBlock{Data: []byte("not-stored")}); err != nil {
		t.Fatal(err)
	}
	if gotMissing, err := rsrc.GetStoredBlock(ctx, missingRef); err != nil || gotMissing != nil {
		t.Fatalf("read-only PutStoredBlock wrote block: %v, %v", gotMissing, err)
	}

	// OpenWritable must refuse a read-only file without modifying it.
	if err := rsrc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(path, 0o600) }()
	if _, err := OpenWritable(ctx, path); err == nil {
		t.Fatal("OpenWritable succeeded on mode 0400 file, want error")
	}
}
