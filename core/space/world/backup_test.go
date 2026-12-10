package space_world

import (
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// TestBackupHold checks that the backup root keeps a pinned checkpoint World
// and retained root through a collection after the Space released them, that
// a publish releases what an earlier index held while another backup's pin
// stays held, that a pin of roots nothing holds fails with ErrRootNotHeld,
// and that releasing every backup releases the root.
func TestBackupHold(t *testing.T) {
	// Build an adapter over a Volume that frees at once, with local state.
	ctx := t.Context()
	a, collect := newVolumeAdapter(t, 1<<20, time.Nanosecond)
	a.so = &floorSpace{bucketObject: *a.so.(*bucketObject), local: kvtx_inmem.NewStore()}
	store := a.pages.StoreOps
	e := &Engine{a: a}

	// install holds a World with one child under the replay base and a
	// retained root under the retained root, as a checkpoint install does.
	install := func(name string, seqno uint64) *BackupHead {
		t.Helper()
		leaf := buildBackupBlock(t, name+" leaf")
		world := buildBackupBlock(t, name+" world", leaf.Ref)
		retained := buildBackupBlock(t, name+" retained")
		if _, err := a.pages.PutBlockBatch(ctx, []*block.PutBatchEntry{leaf, world, retained}); err != nil {
			t.Fatal(err)
		}
		if err := a.moveRoots(ctx, nil, block.NamedRoot{Name: RootReplayBase, Ref: world.Ref}, block.NamedRoot{Name: RootRetained, Ref: retained.Ref}); err != nil {
			t.Fatal(err)
		}
		a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			a.installed = true
			a.checkpoint = &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: world.Ref}}}
			a.checkpointSeqno = seqno
			a.headState = &InnerState{RetainedRoots: []*RetainedRoot{{Name: "r", RootRef: retained.Ref}}}
			broadcast()
		})
		head, _ := e.GetBackupHead()
		if head == nil || !head.World.GetRootRef().EqualsRef(world.Ref) || head.Seqno != seqno || len(head.Retained) != 1 {
			t.Fatalf("backup head %v, want the installed checkpoint at %d", head, seqno)
		}
		return head
	}

	// stored reports whether the Volume stores every root and the World's leaf.
	stored := func(head *BackupHead) bool {
		t.Helper()
		for _, ref := range head.Roots() {
			_, found, err := store.GetBlock(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			if !found {
				return false
			}
		}
		return true
	}

	// Nothing is held before a checkpoint installs.
	if head, _ := e.GetBackupHead(); head != nil {
		t.Fatalf("backup head %v before the first install", head)
	}

	// A pin keeps the first checkpoint after the Space moves past it.
	first := install("first", 1)
	if err := e.PinBackup(ctx, "a", first); err != nil {
		t.Fatal(err)
	}
	second := install("second", 2)
	collect()
	if !stored(first) {
		t.Fatal("the collector freed a pinned backup root")
	}

	// Backup b pins the second, and a's publish of the second releases the
	// first while b's pin keeps the second.
	if err := e.PinBackup(ctx, "b", second); err != nil {
		t.Fatal(err)
	}
	if err := e.PinBackup(ctx, "a", second); err != nil {
		t.Fatal(err)
	}
	if err := e.PublishBackup(ctx, "a", second); err != nil {
		t.Fatal(err)
	}
	third := install("third", 3)
	collect()
	if stored(first) {
		t.Fatal("the first checkpoint stayed stored after every backup moved past it")
	}
	if !stored(second) || !stored(third) {
		t.Fatal("the collector freed a published or installed root")
	}

	// A pin of roots nothing holds fails and holds nothing new.
	if err := e.PinBackup(ctx, "c", first); !errors.Is(err, block.ErrRootNotHeld) {
		t.Fatalf("pin of freed roots = %v, want ErrRootNotHeld", err)
	}

	// An unpin drops a's pin of the third and keeps a's published second.
	if err := e.PinBackup(ctx, "a", third); err != nil {
		t.Fatal(err)
	}
	if err := e.UnpinBackup(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	install("fourth", 4)
	collect()
	if stored(third) {
		t.Fatal("the collector kept an unpinned root")
	}
	if !stored(second) {
		t.Fatal("an unpin released the published root")
	}

	// Releasing both backups releases the root and lets the second go.
	if err := e.ReleaseBackup(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := e.ReleaseBackup(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	ref, err := store.GetRoot(ctx, RootBackup)
	if err != nil {
		t.Fatal(err)
	}
	if !ref.GetEmpty() {
		t.Fatalf("the backup root holds %v after every backup released", ref)
	}
	collect()
	if stored(second) {
		t.Fatal("the second checkpoint stayed stored after every backup released it")
	}
}

// buildBackupBlock returns the entry of a block referencing children.
func buildBackupBlock(t *testing.T, name string, children ...*block.BlockRef) *block.PutBatchEntry {
	t.Helper()
	data := []byte(name)
	for _, c := range children {
		data = append(data, c.MarshalString()...)
	}
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &block.PutBatchEntry{Ref: ref, Data: data, Refs: children, RefsKnown: true}
}
