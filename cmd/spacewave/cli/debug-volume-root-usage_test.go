//go:build !js

package spacewave_cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/cli"
	"github.com/s4wave/spacewave/db/block"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/sirupsen/logrus"
)

// TestDebugVolumeRootUsage measures a stopped temporary Volume whose buckets
// share a block and whose replaced head no root reaches, with refs in two
// groups, and leaves the file unchanged.
func TestDebugVolumeRootUsage(t *testing.T) {
	// Store bucket a's parent of a shared block and its own, bucket b's
	// parent of the shared block, and bucket c's head, replaced once.
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "usage.s4wave")
	vol, err := volume_s4db.NewVolume(ctx, logrus.NewEntry(logrus.New()), &volume_s4db.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	put := func(bucket, data string, prev *block.BlockRef, children ...*block.BlockRef) *block.BlockRef {
		// Store the block, as bucket a's unnamed child when bucket is empty.
		ref, err := block.BuildBlockRef([]byte(data), nil)
		if err != nil {
			t.Fatal(err)
		}
		roots := []block.NamedRoot{{Name: "head", Ref: ref, Previous: prev}}
		if bucket == "" {
			bucket, roots = "a", nil
		}
		entries := []*block.PutBatchEntry{{Ref: ref, Data: []byte(data), Refs: children, RefsKnown: true}}
		if err := vol.SetBucketRoots(ctx, bucket, entries, roots); err != nil {
			t.Fatal(err)
		}
		return ref
	}
	shared, onlyA := put("", "shared block", nil), put("", "only a", nil)
	pa := put("a", "parent a", nil, shared, onlyA)
	pb := put("b", "parent b", nil, shared)
	old := put("c", "old head", nil)
	live := put("c", "live head", old)
	if err := vol.Close(); err != nil {
		t.Fatal(err)
	}

	// Measure through the real flag parser with refs in two groups, one
	// without a label.
	refs := filepath.Join(t.TempDir(), "refs.tsv")
	refLines := "# label and group the refs\n" + shared.MarshalString() + "\tshared block\tleaf\n" +
		pa.MarshalString() + "\tparent a\tparents\n" + pb.MarshalString() + "\t\tparents\n"
	if err := os.WriteFile(refs, []byte(refLines), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	app := &cli.App{Writer: &output, Commands: []*cli.Command{newDebugVolumeRootUsageCommand()}}
	if err := app.RunContext(ctx, []string{"spacewave", "volume-root-usage", "--refs", refs, path}); err != nil {
		t.Fatal(err)
	}

	// Check the rows: buckets and groups by bytes, roots, the refs and the
	// totals.
	report := output.String()
	for _, want := range []string{
		rootUsageHeader +
			"bucket\ta\t1 roots\t\t\t3\t26\t0\t0\t2\t14\n" +
			"bucket\tb\t1 roots\t\t\t2\t20\t0\t0\t1\t8\n" +
			"bucket\tc\t1 roots\t\t\t1\t9\t0\t0\t1\t9\n" +
			"group\tparents\t2 refs\t\t\t4\t34\t0\t0\t3\t22\n" +
			"group\tleaf\t1 refs\t\t\t1\t12\t0\t0\t0\t0\n" +
			"root\ta\thead\tunleased\t" + pa.MarshalString() + "\t3\t26\t0\t0\t2\t14\n" +
			"root\tb\thead\tunleased\t" + pb.MarshalString() + "\t2\t20\t0\t0\t1\t8\n" +
			"root\tc\thead\tunleased\t" + live.MarshalString() + "\t1\t9\t0\t0\t1\t9\n" +
			"ref\t\tshared block\t\t" + shared.MarshalString() + "\t1\t12\t0\t0\t0\t0\n" +
			"ref\t\tparent a\t\t" + pa.MarshalString() + "\t3\t26\t0\t0\t2\t14\n" +
			"ref\t\t" + pb.MarshalString() + "\t\t" + pb.MarshalString() + "\t2\t20\t0\t0\t1\t8\n",
		"# refs together: 4 blocks, 34 B (0 B in blocks of 256 KiB or more); not stored: 0 blocks\n",
		"# stored: 6 blocks, 51 B (0 B in blocks of 256 KiB or more)\n",
		"# reached by a root: 5 blocks, 43 B (0 B in blocks of 256 KiB or more); by more than one bucket: 1 blocks, 12 B",
		"# stored, no root reaches: 1 blocks, 8 B (0 B in blocks of 256 KiB or more); 1 with a child list\n",
		"# reached, not stored: 0 blocks\n",
		"# roots: 3 in 3 buckets; child lists: 6 with 3 entries; block keys skipped: 0\n",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report lacks %q:\n%s", want, report)
		}
	}

	// Check that the measure left the file's bytes as they were.
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("the root usage measure changed the stopped Volume file")
	}
}
