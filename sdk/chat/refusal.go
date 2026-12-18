package spacewave_chat

import (
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

// chatRefused returns a *world.OpRefusedError with msg: a chat operation
// refused from the operation and the World alone, such as a malformed message
// or a history that does not match its index. Every replica that applies the
// operation to the same base refuses it alike.
func chatRefused(msg string) error {
	return world.NewOpRefusedError(errors.New(msg))
}

// refuseLookup refuses err from a lookup of a body the operation requires when
// the object is absent or its block does not decode. Any other error, such as
// a failed read, is returned unchanged and waits.
func refuseLookup(err error) error {
	return world.RefuseDecodeError(world.RefuseObjectNotFound(err))
}

// graphObjectKey returns the object key a graph edge points at. An edge whose
// object is not a key is a stored record the operation cannot use, refused
// from the base alone.
func graphObjectKey(value string) (string, error) {
	key, err := world.GraphValueToKey(value)
	return key, world.RefuseStateError(err)
}
