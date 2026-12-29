package world

import "context"

// rebuiltRootKey marks a context whose object root writes set rebuilt roots.
type rebuiltRootKey struct{}

// WithRebuiltRoot marks the object roots an operation sets with ctx as rebuilt:
// the operation builds every block beneath the root while it applies, except
// blocks its World already reached before the operation or that the operation
// holds another way, such as a payload of a PayloadOperation. Applying the
// operation again, on a restart or on another replica, then builds the blocks
// again, so the World stores none of them for the operation. They reach storage
// with the next stored World, and one a later operation replaced by then never
// does.
//
// A root beneath which the operation names a block staged before it ran, such
// as one a reference in the operation's body names, must not be marked: replay
// reads that block, and nothing else keeps it.
//
// The changelog records that such a root was set as WorldChange_OBJECT_REBUILD
// with the new revision and neither Object block: an entry that linked the new
// or replaced Object block would keep every replaced version in storage until
// the changelog segment rolled off. An object's history therefore has no body
// for these changes, and they cannot be undone from it.
//
// The mark affects only a root set while an operation applies. A root set
// directly in a transaction is always stored with it, since its record holds
// the root and nothing builds it again.
func WithRebuiltRoot(ctx context.Context) context.Context {
	return context.WithValue(ctx, rebuiltRootKey{}, true)
}

// RebuiltRoot reports whether ctx carries WithRebuiltRoot.
func RebuiltRoot(ctx context.Context) bool {
	rebuilt, _ := ctx.Value(rebuiltRootKey{}).(bool)
	return rebuilt
}
