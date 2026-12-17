package volume_sqlite_test

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	volume_sqlite "github.com/s4wave/spacewave/db/volume/sqlite"
	"github.com/sirupsen/logrus"
)

// TestSqliteValueFlowsByFamily checks that the volume reports the values its
// file stored by key family, so a block lands under "block" and not "other".
func TestSqliteValueFlowsByFamily(t *testing.T) {
	// Open a volume and store a block.
	ctx := t.Context()
	conf := volume_sqlite.NewConfig(filepath.Join(t.TempDir(), "volume.db"), "world")
	vol, err := volume_sqlite.NewSqlite(ctx, logrus.NewEntry(logrus.New()), conf)
	if err != nil {
		t.Fatal(err)
	}
	defer vol.Close()
	data := bytes.Repeat([]byte("flows "), 1024)
	if _, _, err := vol.PutBlock(ctx, data, &block.PutOpts{RefsKnown: true}); err != nil {
		t.Fatal(err)
	}

	// The families come in order, and the block's bytes are under "block".
	values := vol.GetFlows().Values
	var names []string
	for _, v := range values {
		names = append(names, v.Family)
	}
	if len(values) != 4 || names[0] != "block" || names[1] != "object" || names[2] != "liveness" || names[3] != "other" {
		t.Fatalf("families = %v; want block, object, liveness, other", names)
	}
	if values[0].Written != uint64(len(data)) || values[0].Freed != 0 || values[3].Written >= uint64(len(data)) {
		t.Fatalf("flows = %+v; want the %d block bytes under block", values, len(data))
	}
}
