package space_world

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
	"testing"

	unixfs_scratch "github.com/s4wave/spacewave/db/unixfs/scratch"
	"github.com/s4wave/spacewave/db/world"
)

func TestIsReplayGapClassifiesStorageAndENOSPC(t *testing.T) {
	if !isReplayGap(syscall.ENOSPC) {
		t.Fatal("expected syscall.ENOSPC to be classified as a replay gap")
	}
	wrapped := &fs.PathError{Op: "write", Path: "/tmp/scratch", Err: syscall.ENOSPC}
	if !isReplayGap(wrapped) {
		t.Fatal("expected wrapped syscall.ENOSPC to be classified as a replay gap")
	}
	storageErr := fmt.Errorf("checkout: %w", &unixfs_scratch.StorageError{Err: errors.New("local temp io")})
	if !isReplayGap(storageErr) {
		t.Fatal("expected unixfs_scratch.StorageError to be classified as a replay gap")
	}
	refused := world.NewOpRefusedError(errors.New("unsafe path"))
	if isReplayGap(refused) {
		t.Fatal("expected deterministic OpRefusedError not to be classified as a replay gap")
	}
}
