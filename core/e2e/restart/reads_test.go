//go:build linux

package restart_test

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	git_remote "github.com/s4wave/spacewave/core/git/remote"
	"github.com/s4wave/spacewave/db/block"
)

const (
	// historyKey is the World object of a repository pushed at once.
	historyKey = "history"
	// bigOid names the one large file whose size grows with the count.
	bigOid = "00000000000000000000000000000000000000000000000000000000000000ff"
	// bigUnit is the part of that file each unit of the count adds.
	bigUnit = 128 << 10
	// extraUnit is the number of unrelated object store keys each unit of the
	// count adds.
	extraUnit = 1000
)

// TestReadsPerRange measures what a newly opened database reads for one item
// of each family, with some items stored and with ten times as many. The items
// themselves have the same size, so only the operations marked as growing may
// read more than a few more tree blocks. A read of 32 KiB or more of a large
// file also reads up to 4 MiB ahead, whatever the size of the file.
func TestReadsPerRange(t *testing.T) {
	const few = 10
	small, large := measureReads(t, few), measureReads(t, 10*few)
	for i, at := range small {
		many := large[i]
		t.Logf("%-28s %4d blocks %8d bytes %8d file bytes, then %4d blocks %8d bytes %8d file bytes",
			at.name, at.blocks, at.bytes, at.fileBytes, many.blocks, many.bytes, many.fileBytes)
		if !at.grows && many.blocks > at.blocks+4 {
			t.Errorf("%s reads %d blocks of %d items and %d of %d", at.name, at.blocks, few, many.blocks, 10*few)
		}
		if !at.grows && many.fileBytes > 1<<20 {
			t.Errorf("%s reads %d bytes from the file at %d items", at.name, many.fileBytes, 10*few)
		}
	}
}

// readCost is the cost of one operation.
type readCost struct {
	// name describes the operation.
	name string
	// grows is set when the operation reads more with more items.
	grows bool
	// blocks and bytes count the World blocks it read.
	blocks, bytes uint64
	// fileBytes is what it read from files, less what the database held in
	// memory from opening.
	fileBytes int64
}

// measureReads stores count revisions and measures each operation on them.
func measureReads(t *testing.T, count int) []readCost {
	// Store the revisions, and keep one commit to push later.
	t.Helper()
	ctx := t.Context()
	gitDir, commits := newRepo(t, 10*count+1)
	path := filepath.Join(t.TempDir(), "world")
	s := openStores(t, path, commits, gitDir)
	for rev := 1; rev <= count; rev++ {
		if err := s.write(ctx, rev); err != nil {
			t.Fatal(err)
		}
	}

	// Add a history pushed at once, a file and a key range that grow with the
	// count.
	newest := commits[10*count-1]
	history := func(s *stores, dir, input string) error {
		return git_remote.NewHelper(s.tb.Engine, historyKey, dir).Run(ctx, strings.NewReader(input), io.Discard)
	}
	if err := history(s, gitDir, "push "+newest+":refs/heads/master\n\n"); err != nil {
		t.Fatal(err)
	}
	bigSize := int64(count) * bigUnit
	if err := s.lfs.Put(ctx, bigOid, bigSize, rand.NewChaCha8([32]byte{})); err != nil {
		t.Fatal(err)
	}
	if err := s.putExtra(ctx, count*extraUnit); err != nil {
		t.Fatal(err)
	}

	// Finish the upkeep, and note the backups to restore one later.
	collectAll(t, s)
	backups, err := s.snapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.tb.Release()

	// Clone each history but for its newest commit.
	clone := func(commit string) string {
		dir := t.TempDir()
		runGit(t, dir, "", "init", "-q", "--bare")
		runGit(t, dir, "", "fetch", "-q", gitDir, commit+":refs/heads/master")
		return dir
	}
	pushedClone, historyClone := clone(commits[count-2]), clone(commits[10*count-2])

	// Run each operation on a newly opened database.
	var costs []readCost
	for _, op := range []struct {
		name  string
		grows bool
		run   func(ctx context.Context, s *stores) error
	}{
		{"block store state", false, func(ctx context.Context, s *stores) error {
			_, err := s.readState(ctx, count/2)
			return err
		}},
		{"64 of the stored keys", false, func(ctx context.Context, s *stores) error {
			_, err := s.readObjects(ctx)
			return err
		}},
		{"large file of 300 KiB", false, func(ctx context.Context, s *stores) error {
			data, oid := largeObject(count / 2)
			return s.readLargeRange(ctx, oid, 0, int64(len(data)))
		}},
		{"16 KiB of a growing file", false, func(ctx context.Context, s *stores) error {
			return s.readLargeRange(ctx, bigOid, bigSize/2, 16<<10)
		}},
		{"list of backups", true, func(ctx context.Context, s *stores) error {
			_, err := s.snapshots(ctx)
			return err
		}},
		{"restore of one backup", false, func(ctx context.Context, s *stores) error {
			_, err := s.restore(ctx, backups[count/2], t.TempDir())
			return err
		}},
		{"list of branches", false, func(ctx context.Context, s *stores) error {
			_, err := s.branch(ctx)
			return err
		}},
		{"fetch after many pushes", true, func(ctx context.Context, s *stores) error {
			h := git_remote.NewHelper(s.tb.Engine, repoKey, pushedClone)
			return h.Run(ctx, strings.NewReader("fetch "+commits[count-1]+" refs/heads/master\n\n"), io.Discard)
		}},
		{"push after many pushes", true, func(ctx context.Context, s *stores) error {
			return s.push(ctx, count+1)
		}},
		{"fetch of a long history", true, func(ctx context.Context, s *stores) error {
			h := git_remote.NewHelper(s.tb.Engine, historyKey, historyClone)
			return h.Run(ctx, strings.NewReader("fetch "+newest+" refs/heads/master\n\n"), io.Discard)
		}},
		{"push to a long history", true, func(ctx context.Context, s *stores) error {
			h := git_remote.NewHelper(s.tb.Engine, historyKey, gitDir)
			return h.Run(ctx, strings.NewReader("push "+commits[10*count]+":refs/heads/master\n\n"), io.Discard)
		}},
	} {
		s := openStoresWithGC(t, path, commits, gitDir, false)
		ctx, counter := block.WithReadCounter(ctx)
		start := fileReads(t)
		if err := op.run(ctx, s); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		read := counter.Snapshot()
		costs = append(costs, readCost{
			name:      op.name,
			grows:     op.grows,
			blocks:    read.BlockReadCount,
			bytes:     read.BlockReadBytes,
			fileBytes: fileReads(t) - start,
		})
		s.tb.Release()
	}
	return costs
}

// putExtra stores count keys on each side of the range putObjects replaces.
func (s *stores) putExtra(ctx context.Context, count int) error {
	tx, err := s.objects.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()
	value := bytes.Repeat([]byte("x"), 100)
	for i := range count {
		for _, prefix := range []string{"extra/", "other/"} {
			if err := tx.Set(ctx, []byte(prefix+strconv.Itoa(i)), value); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

// fileReads returns the bytes this process has read from files.
func fileReads(t *testing.T) int64 {
	t.Helper()
	data, err := os.ReadFile("/proc/self/io")
	if err != nil {
		t.Skip(err)
	}
	line, _, _ := strings.Cut(string(data), "\n")
	count, err := strconv.ParseInt(strings.TrimPrefix(line, "rchar: "), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return count
}
