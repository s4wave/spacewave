package os_build_service

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_build "github.com/s4wave/spacewave/os/build"
)

// writerWatchEngine measures its write transactions.
type writerWatchEngine struct {
	world.Engine
	// stages counts the block stages opened inside a write transaction.
	stages int
	// held is the total time write transactions stayed open.
	held time.Duration
}

// NewTransaction opens a transaction and measures it while it can write.
func (e *writerWatchEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil || !write {
		return tx, err
	}
	return &writerWatchTx{Tx: tx, engine: e, opened: time.Now()}, nil
}

// writerWatchTx is a write transaction of a writerWatchEngine.
type writerWatchTx struct {
	world.Tx
	engine *writerWatchEngine
	opened time.Time
}

// StageWorldState counts a stage for new blocks opened under the writer.
func (t *writerWatchTx) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	t.engine.stages++
	return t.Tx.StageWorldState(ctx)
}

// Commit commits the transaction and records how long it was open.
func (t *writerWatchTx) Commit(ctx context.Context) error {
	defer func() { t.engine.held += time.Since(t.opened) }()
	return t.Tx.Commit(ctx)
}

// bytesFetcher serves the same archive for every request.
type bytesFetcher []byte

// FetchArchive returns the archive.
func (f bytesFetcher) FetchArchive(context.Context, *DownloadRequirement) ([]byte, error) {
	return f, nil
}

// downloadRequirement requires the archive name whose content is data.
func downloadRequirement(name string, data []byte) []*DownloadRequirement {
	digest, _ := verifyPinnedArchiveDigest(data, "")
	return []*DownloadRequirement{{Filename: name, Sha256: digest}}
}

// TestEnsureDownloadsWritesArchivesOutsideWriter requires a new cache to store
// its archives without holding the World writer.
func TestEnsureDownloadsWritesArchivesOutsideWriter(t *testing.T) {
	// Fill a new cache through an engine that watches its writer.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	engine := &writerWatchEngine{Engine: tb.Engine}
	data := make([]byte, 1<<20)
	res, err := EnsureDownloadsInCache(ctx, engine, tb.WorldState, "", "", downloadRequirement("a.tar", data), bytesFetcher(data), time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}

	// Require the archive in the tree and no blocks written under the writer.
	tree, err := os_build.InspectUnixFSTree(ctx, tb.WorldState, "dl", res.FrozenRef)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Entries) != 1 || tree.TotalBytes != int64(len(data)) {
		t.Errorf("entries = %+v", tree.Entries)
	}
	if engine.stages != 0 {
		t.Errorf("staged blocks %d times while holding the World writer", engine.stages)
	}
}

// TestEnsureDownloadsKeepsAnotherPlannersArchive requires a merge to start over
// when another planner fills the cache between its read and its write.
func TestEnsureDownloadsKeepsAnotherPlannersArchive(t *testing.T) {
	// Add archive b just before the merge of archive a opens its transaction.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	add := func(engine world.Engine, name string) *DownloadsCacheResult {
		data := []byte("archive " + name)
		res, err := EnsureDownloadsInCache(ctx, engine, tb.WorldState, "", "os/downloads/shared", downloadRequirement(name, data), bytesFetcher(data), time.Unix(1, 0))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := add(&beforeWriteEngine{Engine: tb.Engine, before: func() { add(tb.Engine, "b.tar") }}, "a.tar")

	// Require both archives in the frozen tree.
	tree, err := os_build.InspectUnixFSTree(ctx, tb.WorldState, "dl", res.FrozenRef)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Entries) != 2 {
		t.Errorf("entries = %+v, want a.tar and b.tar", tree.Entries)
	}
}

// BenchmarkEnsureDownloadsWriterHold reports how long adding one archive of each
// size holds the World writer.
func BenchmarkEnsureDownloadsWriterHold(b *testing.B) {
	for _, size := range []int{4 << 20, 40 << 20} {
		b.Run(strconv.Itoa(size>>20)+"MiB", func(b *testing.B) {
			// Open a World and make incompressible content for the archive.
			ctx := b.Context()
			tb, err := forge_testbed.Default(ctx)
			if err != nil {
				b.Fatal(err)
			}
			defer tb.Release()
			engine := &writerWatchEngine{Engine: tb.Engine}
			data := make([]byte, size)
			state := uint64(1)
			for i := range data {
				state = state*6364136223846793005 + 1442695040888963407
				data[i] = byte(state >> 56)
			}

			// Add the archive to a new cache in each round.
			for i := 0; b.Loop(); i++ {
				data[0]++
				key := "os/downloads/" + strconv.Itoa(i)
				if _, err := EnsureDownloadsInCache(ctx, engine, tb.WorldState, "", key, downloadRequirement("a.tar", data), bytesFetcher(data), time.Unix(1, 0)); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(engine.held.Nanoseconds())/float64(b.N), "writer-ns/op")
		})
	}
}
