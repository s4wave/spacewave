package peersync

import (
	"context"

	"github.com/s4wave/spacewave/core/sobject"
)

// Options is the account's part of the sync: what it runs for each object and
// what it offers its peers. The generation's run goroutine calls each function,
// so none may wait for the sync to stop.
type Options struct {
	// BucketID returns the bucket of the block store an object uses.
	BucketID func(ref *sobject.SharedObjectRef) string
	// StartObject prepares the work that keeps an object in sync on g. The sync
	// runs it, and ends ctx when the object leaves the list.
	StartObject func(ctx context.Context, g *Generation, entry *sobject.SharedObjectListEntry) (*Object, error)
	// StartServices starts what the account offers its peers on g, once its
	// objects started. An error fails the start.
	StartServices func(ctx context.Context, g *Generation) error
}
