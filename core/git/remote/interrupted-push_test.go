package git_remote

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/sirupsen/logrus"
)

// errWriteLost is the storage failure faultStore injects.
var errWriteLost = errors.New("injected write failure")

// faultStore is a block store that can refuse one write.
type faultStore struct {
	block.StoreOps
	// writes counts down to the write to refuse, which it reaches at zero.
	writes *atomic.Int64
}

// fault returns an error for the chosen write.
func (s *faultStore) fault() error {
	if s.writes.Add(-1) == 0 {
		return errWriteLost
	}
	return nil
}

// PutBlock stores a block unless its write is refused.
func (s *faultStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	if err := s.fault(); err != nil {
		return nil, false, err
	}
	return s.StoreOps.PutBlock(ctx, data, opts)
}

// PutBlockBatch stores a batch unless its write is refused.
func (s *faultStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	if err := s.fault(); err != nil {
		return nil, err
	}
	return s.StoreOps.PutBlockBatch(ctx, entries)
}

// SetRoots moves roots unless the write is refused.
func (s *faultStore) SetRoots(ctx context.Context, blocks []*block.PutBatchEntry, roots []block.NamedRoot) error {
	if err := s.fault(); err != nil {
		return err
	}
	return s.StoreOps.SetRoots(ctx, blocks, roots)
}

// BeginReadOperation keeps the faults across read scopes.
func (s *faultStore) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	inner, release, err := s.StoreOps.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	return &faultStore{StoreOps: inner, writes: s.writes}, release, nil
}

// OpenStage keeps the faults across staged writes.
func (s *faultStore) OpenStage(ctx context.Context) (block.StoreOps, func(), error) {
	staged, release, err := block.OpenStage(ctx, s.StoreOps)
	if err != nil {
		return nil, nil, err
	}
	return &faultStore{StoreOps: staged, writes: s.writes}, release, nil
}

// newFaultWorld returns an empty World and the store that holds it.
func newFaultWorld(t *testing.T) (world.Engine, *faultStore) {
	t.Helper()
	log := logrus.New()
	log.SetLevel(logrus.PanicLevel)
	le := logrus.NewEntry(log)
	store := &faultStore{StoreOps: block_mock.NewMockStore(0), writes: &atomic.Int64{}}
	cursor := bucket_lookup.NewCursor(t.Context(), nil, le, nil, store, nil, nil, nil, nil)
	engine, err := world_block.NewEngine(t.Context(), le, cursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	return engine, store
}

// TestInterruptedPushKeepsRepo refuses each storage write of a push in turn.
// Whatever Git is told, the Repo must hold its old branch or the new one with a
// complete history, and a repeated push must succeed.
func TestInterruptedPushKeepsRepo(t *testing.T) {
	// Commit two histories, the second extending the first.
	ctx := t.Context()
	src := newLocalRepo(t)
	oldHead := commitVersions(t, src, 0, 3)
	gitCmd(t, src, "branch", "old")
	newHead := commitVersions(t, src, 3, 6)
	gitDir := filepath.Join(src, ".git")
	const pushNew = "push refs/heads/master:refs/heads/master\npush refs/heads/old:refs/heads/other\n\n"

	// Refuse one write later in each new World, until the push needs no more.
	for refuse, reached := int64(1), true; reached; refuse++ {
		// Push the first history, then the second over the failing write.
		engine, store := newFaultWorld(t)
		if got := run(t, ctx, NewHelper(engine, testRepoKey, gitDir), "push refs/heads/old:refs/heads/master\n\n"); got != "ok refs/heads/master\n\n" {
			t.Fatalf("first push = %q", got)
		}
		store.writes.Store(refuse)
		var out strings.Builder
		h := NewHelper(engine, testRepoKey, gitDir)
		pushErr := h.Run(ctx, strings.NewReader(pushNew), &out)
		reached = store.writes.Swap(0) <= 0
		ok := strings.Contains(out.String(), "ok refs/heads/master\n")

		// A new reader lists one of the two branches and fetches all of it.
		list := func() string { return run(t, ctx, NewHelper(engine, testRepoKey, ""), "list\n\n") }
		want := oldHead
		if refs := list(); ok && !strings.Contains(refs, newHead+" refs/heads/master") {
			t.Fatalf("write %d refused: push says ok, repo lists %q", refuse, refs)
		} else if strings.Contains(refs, newHead+" refs/heads/master") {
			want = newHead
		} else if !strings.Contains(refs, oldHead+" refs/heads/master") {
			t.Fatalf("write %d refused: repo lists %q", refuse, refs)
		}
		fetchAll := func(head string) {
			t.Helper()
			dst := newLocalRepo(t)
			var got strings.Builder
			err := NewHelper(engine, testRepoKey, filepath.Join(dst, ".git")).Run(ctx, strings.NewReader("fetch "+head+" refs/heads/master\n\n"), &got)
			if err != nil {
				t.Fatalf("write %d refused (push %q, %v): fetch: %v", refuse, out.String(), pushErr, err)
			}
			gitCmd(t, dst, "fsck", "--full", "--no-dangling", head)
		}
		fetchAll(want)

		// The same push succeeds once storage recovers.
		if got := run(t, ctx, NewHelper(engine, testRepoKey, gitDir), pushNew); got != "ok refs/heads/master\nok refs/heads/other\n\n" {
			t.Fatalf("write %d refused: repeated push = %q", refuse, got)
		}
		fetchAll(newHead)
	}
}
