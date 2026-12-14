package measurecache

import (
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
