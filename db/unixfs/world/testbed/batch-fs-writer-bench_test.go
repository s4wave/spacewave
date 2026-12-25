package unixfs_world_testbed

import (
	"bytes"
	"io"
	"strconv"
	"testing"
	"time"

	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/sirupsen/logrus"
)

// BenchmarkBatchFSWriter uploads a tree of small files and symlinks in one
// batch, as a package manager's module directory arrives. The commit merges
// the tree while it holds the World's writer.
func BenchmarkBatchFSWriter(b *testing.B) {
	for _, tree := range []struct {
		name        string
		dirs, files int
	}{
		{name: "dirs-100", dirs: 100, files: 4},
		{name: "dirs-2000", dirs: 2000, files: 4},
		{name: "flat-4000", dirs: 1, files: 4000},
	} {
		b.Run(tree.name, func(b *testing.B) {
			benchmarkBatchFSWriter(b, tree.dirs, tree.files)
		})
	}
}

// benchmarkBatchFSWriter uploads dirs directories, each with that many files
// and as many symlinks, under a new directory per iteration.
func benchmarkBatchFSWriter(b *testing.B, dirs, files int) {
	// Build a World holding a filesystem.
	ctx := b.Context()
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	htb, err := hydra_testbed.NewTestbed(ctx, logrus.NewEntry(logger))
	if err != nil {
		b.Fatal(err)
	}
	wtb, err := world_testbed.NewTestbed(htb)
	if err != nil {
		b.Fatal(err)
	}
	root, err := InitTestbed(wtb, objKey, true)
	if err != nil {
		b.Fatal(err)
	}
	defer root.Release()

	// Upload one tree per iteration, timing the ingest and commit apart.
	ts := time.Unix(1, 0)
	content := bytes.Repeat([]byte("x"), 100)
	var ingest, commit time.Duration
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		// Queue the tree's directories, files and symlinks.
		start := time.Now()
		bw := unixfs_world.NewBatchFSWriter(wtb.WorldState, objKey, unixfs_world.FSType_FSType_FS_NODE, wtb.Volume.GetPeerID())
		top := "upload-" + strconv.Itoa(i)
		if err := bw.AddDir(ctx, nil, top, 0o755, ts); err != nil {
			b.Fatal(err)
		}
		for d := range dirs {
			dir := "dir-" + strconv.Itoa(d)
			if err := bw.AddDir(ctx, []string{top}, dir, 0o755, ts); err != nil {
				b.Fatal(err)
			}
			for f := range files {
				name := "file-" + strconv.Itoa(f)
				if err := bw.AddFile(ctx, []string{top, dir}, name, unixfs.NewFSCursorNodeType_File(), int64(len(content)), bytes.NewReader(content), 0o644, ts); err != nil {
					b.Fatal(err)
				}
				if err := bw.AddSymlink(ctx, []string{top, dir}, "link-"+strconv.Itoa(f), []string{name}, false, ts); err != nil {
					b.Fatal(err)
				}
			}
		}
		ingest += time.Since(start)

		// Commit the tree in one transaction.
		start = time.Now()
		if err := bw.Commit(ctx); err != nil {
			b.Fatal(err)
		}
		commit += time.Since(start)
		bw.Release()
	}

	// Report the time in each phase.
	b.ReportMetric(float64(ingest.Milliseconds())/float64(b.N), "ingest-ms/op")
	b.ReportMetric(float64(commit.Milliseconds())/float64(b.N), "commit-ms/op")
}
