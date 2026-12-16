package unixfs

import (
	"context"
	"testing"
)

// fakeHandleCursor is a cursor over a fakeOps that lives past the cursor.
type fakeHandleCursor struct {
	ops *fakeOps
}

// CheckReleased reports false.
func (c *fakeHandleCursor) CheckReleased() bool { return false }

// GetProxyCursor returns no proxy.
func (c *fakeHandleCursor) GetProxyCursor(context.Context) (FSCursor, error) { return nil, nil }

// AddChangeCb ignores the callback.
func (c *fakeHandleCursor) AddChangeCb(FSCursorChangeCb) {}

// GetCursorOps returns the shared ops.
func (c *fakeHandleCursor) GetCursorOps(context.Context) (FSCursorOps, error) { return c.ops, nil }

// Release does nothing: the ops are shared.
func (c *fakeHandleCursor) Release() {}

// TestFSHandleCursorReleasesItsOps releases a cursor that does not own its
// handle and checks that the ops it returned report released, as the FSCursor
// contract requires, while the handle and its ops stay open for other users.
func TestFSHandleCursorReleasesItsOps(t *testing.T) {
	// Open a handle over ops and a cursor on it that does not own the handle.
	ctx := t.Context()
	shared := &fakeOps{}
	handle, err := NewFSHandle(&fakeHandleCursor{ops: shared})
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Release()
	cursor := NewFSHandleCursor(handle, false, nil)
	ops, err := cursor.GetCursorOps(ctx)
	if err != nil || ops == nil || ops.CheckReleased() {
		t.Fatalf("ops of a live cursor: %v, %v", ops, err)
	}

	// Releasing the cursor releases its ops, not the handle's.
	cursor.Release()
	if !ops.CheckReleased() {
		t.Fatal("the cursor's ops report open after the cursor was released")
	}
	if shared.CheckReleased() || handle.CheckReleased() {
		t.Fatal("releasing the cursor released the handle or its shared ops")
	}
}
