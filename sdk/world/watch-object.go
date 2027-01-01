package s4wave_world

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// watchValue is the change detection WatchWorldObject needs from a value.
type watchValue[T any] interface {
	// EqualVT reports whether the value equals other.
	EqualVT(other T) bool
}

// ReadWorldBlock reads one block of type T from an object state. It returns
// a nil T without error when the object carries no block yet.
func ReadWorldBlock[T any, PT block.Ptr[T]](
	ctx context.Context,
	objState world.ObjectState,
) (PT, error) {
	var out PT
	_, _, err := world.AccessObjectState(ctx, objState, false, func(bcs *block.Cursor) error {
		var uerr error
		out, uerr = block.UnmarshalBlock[T, PT](ctx, bcs)
		return uerr
	})
	return out, err
}

// WatchWorldObject streams re-reads of one world object as it changes. ws must
// be engine backed, so its object handles read the object now at their key.
// read runs after each change, and once for changes close together. emit runs
// after each read with changed reporting whether the value differs (EqualVT)
// from the previous read. An object created again under the same key is a
// change, even at a lower revision. The watch ends with world.ErrObjectNotFound
// when it finds no object, or when ctx is canceled.
func WatchWorldObject[T watchValue[T]](
	ctx context.Context,
	ws world.WorldState,
	objectKey string,
	read func(ctx context.Context, objState world.ObjectState) (T, error),
	emit func(state T, changed bool) error,
) error {
	// Acquire the watched World object and release it when the watch ends.
	objState, found, err := ws.GetObject(ctx, objectKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return err
	}
	if !found {
		return world.ErrObjectNotFound
	}

	// Track the last emitted block while observing object changes.
	var lastSent T
	for {
		// Stop the object watch when its context is canceled.
		if err := ctx.Err(); err != nil {
			return err
		}

		// Read the object root that the next wait must differ from.
		seen, err := world.GetObjectRoot(ctx, ws, objectKey)
		if err != nil {
			return err
		}
		if !seen.Exists {
			return world.ErrObjectNotFound
		}

		// Read the block from the current object state.
		state, err := read(ctx, objState)
		if err != nil {
			return err
		}

		// Emit the block and retain it when its value changes.
		changed := any(lastSent) == nil || !state.EqualVT(lastSent)
		if err := emit(state, changed); err != nil {
			return err
		}
		if changed {
			lastSent = state
		}

		// Wait for the object to change, or to be deleted or replaced.
		if err := world.WaitObjectChange(ctx, ws, seen); err != nil {
			return err
		}
	}
}
