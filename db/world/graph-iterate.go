package world

import (
	"context"

	"github.com/pkg/errors"
)

// ErrGraphIterationReplayed is returned by a WorldState that had to retry a
// graph iteration on a replacement snapshot after its callback already ran,
// since replaying would report quads twice or out of order.
var ErrGraphIterationReplayed = errors.New("graph iteration replayed after quads were delivered")

// errStopGraphIteration ends a collecting iteration once its limit is reached.
// It never leaves CollectGraphQuads.
var errStopGraphIteration = errors.New("stop graph iteration")

// GraphQuadIterator is the part of a WorldState that streams graph quads.
type GraphQuadIterator interface {
	// IterateGraphQuads calls cb with each quad matching filter.
	IterateGraphQuads(ctx context.Context, filter GraphQuad, cb func(GraphQuad) error) error
}

// CollectGraphQuads collects the quads of filter that it yields into a slice,
// stopping after limit quads when limit is set. It implements LookupGraphQuads
// over IterateGraphQuads. It returns nil when no quad matches.
func CollectGraphQuads(ctx context.Context, it GraphQuadIterator, filter GraphQuad, limit uint32) ([]GraphQuad, error) {
	// Append each quad, stopping with a private error at the limit.
	var quads []GraphQuad
	err := it.IterateGraphQuads(ctx, filter, func(q GraphQuad) error {
		quads = append(quads, q)
		if limit != 0 && uint32(len(quads)) >= limit { //nolint:gosec
			return errStopGraphIteration
		}
		return nil
	})

	// The limit is a successful end of the lookup, not an error.
	if errors.Is(err, errStopGraphIteration) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return quads, nil
}

// IterateGraphQuadSlice calls cb with each quad of quads in order, stopping at
// the first error cb returns or when ctx is canceled. A remote WorldState with
// no streaming RPC uses it to serve IterateGraphQuads from a collected lookup.
func IterateGraphQuadSlice(ctx context.Context, quads []GraphQuad, cb func(GraphQuad) error) error {
	for _, q := range quads {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := cb(q); err != nil {
			return err
		}
	}
	return nil
}
