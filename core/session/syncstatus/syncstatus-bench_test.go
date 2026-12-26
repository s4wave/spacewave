package session_syncstatus

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
)

// replicatingAccount is a local account that replicates many Spaces.
type replicatingAccount struct {
	openLocalAccount

	// progress is the copy progress of each Space.
	progress []*provider_local.AccountReplicaCopyState
	// list is the account's shared object list.
	list *sobject.SharedObjectList
}

// GetP2PSyncSnapshotWithWait implements localAccount.
func (*replicatingAccount) GetP2PSyncSnapshotWithWait() (bool, <-chan struct{}) {
	return true, make(<-chan struct{})
}

// GetAccountCopyProgress implements localAccount.
func (a *replicatingAccount) GetAccountCopyProgress() ([]*provider_local.AccountReplicaCopyState, <-chan struct{}) {
	return a.progress, make(chan struct{})
}

// GetSharedObjectList implements localAccount.
func (a *replicatingAccount) GetSharedObjectList() *sobject.SharedObjectList {
	return a.list
}

// newReplicatingAccount returns an account that replicates n Spaces, whose
// progress is listed in the opposite order of the Spaces.
func newReplicatingAccount(tb testing.TB, n int) *replicatingAccount {
	tb.Helper()
	acc := &replicatingAccount{
		progress: make([]*provider_local.AccountReplicaCopyState, n),
		list:     &sobject.SharedObjectList{},
	}
	for i := range n {
		// List the Space under a distinct name.
		meta, err := space.NewSharedObjectMeta("Space " + strconv.Itoa(i))
		if err != nil {
			tb.Fatal(err)
		}
		id := fmt.Sprintf("01kspace%018d", i)
		acc.list.SharedObjects = append(acc.list.SharedObjects, &sobject.SharedObjectListEntry{
			Ref:  sobject.NewSharedObjectRef("local", "account", id, id),
			Meta: meta,
		})

		// Record its copy progress, complete for every other Space.
		acc.progress[n-1-i] = &provider_local.AccountReplicaCopyState{
			ObjectId: id, Blocks: uint64(i) + 1, Complete: i%2 == 0,
		}
	}
	return acc
}

// BenchmarkBuildLocalSyncStatus builds the status a watcher reads again after
// each transfer change of an account that replicates many Spaces.
func BenchmarkBuildLocalSyncStatus(b *testing.B) {
	for _, spaces := range []int{16, 256, 2048} {
		b.Run("spaces="+strconv.Itoa(spaces), func(b *testing.B) {
			// Build the snapshot of an account with this many Spaces.
			acc := newReplicatingAccount(b, spaces)
			sess := &testSyncStatusSession{acc: acc}
			now := time.Now()
			b.ReportAllocs()
			for b.Loop() {
				_, _ = buildLocalSyncStatusSnapshot(sess, acc, nil, now)
			}
		})
	}
}

// TestBuildLocalSyncStatusCopies checks that each Space shows its own copy
// progress, whatever the order of the progress list, and that a Space without
// progress shows as pending.
func TestBuildLocalSyncStatusCopies(t *testing.T) {
	// Drop the progress of the last Space, which is listed first.
	acc := newReplicatingAccount(t, 5)
	acc.progress = acc.progress[1:]
	resp, _ := buildLocalSyncStatusSnapshot(&testSyncStatusSession{acc: acc}, acc, nil, time.Now())

	// Match each Space with its progress.
	copies := resp.GetPeer().GetLocalCopies()
	if len(copies) != 5 {
		t.Fatalf("copies = %d, want 5", len(copies))
	}
	for i, item := range copies {
		blocks, complete := uint64(i)+1, i%2 == 0
		if i == 4 {
			blocks, complete = 0, false
		}
		if item.GetDisplayName() != "Space "+strconv.Itoa(i) || item.GetBlocks() != blocks || item.GetComplete() != complete {
			t.Fatalf("copy %d = %v, want %d blocks, complete %v", i, item, blocks, complete)
		}
	}
	if pending := resp.GetPeer().GetTransfer().GetPendingDownloadCount(); pending != 3 {
		t.Fatalf("pending downloads = %d, want 3", pending)
	}
}
