package unixfs_access

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
)

// TestRotatingAccessForgetsReleased checks that an access keeps its callback
// only until its release, and that a rotation calls the callbacks still held.
func TestRotatingAccessForgetsReleased(t *testing.T) {
	// Publish a provider.
	access := NewRotatingAccess()
	access.SetCurrent(func(context.Context, func()) (*unixfs.FSHandle, func(), error) {
		return nil, func() {}, nil
	})

	// Access and release it, leaving one access open.
	called := 0
	for i := range 100 {
		_, release, err := access.AccessUnixFS(t.Context(), func() { called++ })
		if err != nil {
			t.Fatal(err)
		}
		if i != 0 {
			release()
		}
	}
	if len(access.waiters) != 1 {
		t.Fatalf("%d callbacks held for one open access", len(access.waiters))
	}

	// A rotation releases the open access alone.
	access.SetBlocked()
	if called != 1 {
		t.Fatalf("rotation called %d callbacks, want 1", called)
	}
}
