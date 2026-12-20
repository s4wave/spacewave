package world_block

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// objectBodyLookahead is how many body lookups a read-only state runs at once
// for one page, matching the Okra batch walk's loads in flight. A cold page of
// N bodies then waits on about N/16 lookups' dependent reads instead of N.
const objectBodyLookahead = 16

// GetObjectBodiesBatchPage reads one page of object bodies and the seqno of
// this world state, each body through its object. A read-only state overlaps
// the lookups, since its trees serve concurrent reads. A write state reads one
// at a time, as its held writes are not safe to read concurrently.
func (t *WorldState) GetObjectBodiesBatchPage(ctx context.Context, keys []string, byteBudget int) ([]*world.ObjectBody, uint32, uint64, error) {
	width := objectBodyLookahead
	if t.write {
		width = 1
	}
	return world.LookupObjectBodiesPage(ctx, t, keys, byteBudget, width)
}

// GetObjectBodiesBatchPageConditional reads one page of object bodies,
// skipping root block fetches for read-only objects whose (Rev, ModSeqno)
// matches known when ModSeqno stamping is enabled. Write states or disabled
// ModSeqno stamping always perform full reads.
func (t *WorldState) GetObjectBodiesBatchPageConditional(
	ctx context.Context,
	keys []string,
	known []world.ObjectBodyVersion,
	byteBudget int,
) ([]*world.ObjectBody, uint32, uint64, error) {
	if t.write || modSeqnoOff || len(known) == 0 {
		return t.GetObjectBodiesBatchPage(ctx, keys, byteBudget)
	}
	return world.LookupObjectBodiesPageConditional(ctx, t, keys, known, byteBudget, objectBodyLookahead)
}

// DecodeObjectBodies decodes object bodies in process through the block
// cursor, so the decoded-block cache answers repeated reads. Lookahead matches
// GetObjectBodiesBatchPage.
func (t *WorldState) DecodeObjectBodies(ctx context.Context, keys []string, ctor func() block.Block) ([]*world.ObjectBody, bool, error) {
	width := objectBodyLookahead
	if t.write {
		width = 1
	}
	bodies, err := world.LookupObjectBodiesDecoded(ctx, t, keys, ctor, width)
	return bodies, err == nil, err
}

// _ is a type assertion.
var (
	_ world.ConditionalObjectBodyBatcher = (*WorldState)(nil)
	_ world.ObjectBodyDecoder            = (*WorldState)(nil)
)
