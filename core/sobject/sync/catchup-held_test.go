package sobject_sync

import (
	"bytes"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
)

// TestRestoreRequestHeldBoundsRepeatedRuns checks that a snapshot cannot place
// the held operations again and again to rebuild a state no peer could send,
// while a state that fits still restores.
func TestRestoreRequestHeldBoundsRepeatedRuns(t *testing.T) {
	// Hold 1 MiB of operations.
	const count = 1024
	held := &sobject.SOState{}
	for range count {
		held.Ops = append(held.Ops, &sobject.SOOperation{Inner: bytes.Repeat([]byte{1}, 1024)})
	}

	// Place all of them a growing number of times.
	for _, tc := range []struct {
		repeats int
		want    error
	}{{1, nil}, {2, nil}, {1000, errHeldRecord}} {
		restore := &SOSyncRestore{}
		for i := range tc.repeats {
			restore.Ops = append(restore.Ops, &SOSyncHeldRun{Index: uint32(i * count), Count: count})
		}
		state := &sobject.SOState{}
		if err := restoreRequestHeld(state, held, &SOSyncSnapshot{Restore: restore}); !errors.Is(err, tc.want) {
			t.Errorf("%d repeats: err = %v, want %v", tc.repeats, err, tc.want)
		}
		if tc.want == nil && len(state.GetOps()) != tc.repeats*count {
			t.Errorf("%d repeats: restored %d operations", tc.repeats, len(state.GetOps()))
		}
	}
}
