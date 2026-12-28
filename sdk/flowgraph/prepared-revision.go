package s4wave_flowgraph

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// PreparedRevisionPredicate links a Flowgraph to each staged candidate
// FlowgraphPreparedRevision object without altering the live graph body.
const PreparedRevisionPredicate = "<flowgraph/prepared>"

// NewFlowgraphPreparedRevisionBlock constructs the stored prepared revision block.
func NewFlowgraphPreparedRevisionBlock() block.Block {
	return &FlowgraphPreparedRevision{}
}

// PreparedRevisionKey returns the World object key holding preparedID for flowgraphKey.
func PreparedRevisionKey(flowgraphKey, preparedID string) string {
	return flowgraphKey + "/prepared/" + preparedID
}

// ValidatePreparedRevisionID requires a non-empty single path segment ID.
func ValidatePreparedRevisionID(id string) error {
	clean := strings.TrimSpace(id)
	if clean == "" || clean != id {
		return errors.New("prepared_id must be non-empty without surrounding whitespace")
	}
	if clean == "." || clean == ".." || strings.ContainsAny(clean, "/\\ \t\r\n") {
		return errors.Errorf("prepared_id %q must be a single path segment", id)
	}
	return nil
}

// PrepareFlowgraphRevision validates a candidate edit against the live
// Flowgraph and stores it as a durable FlowgraphPreparedRevision without
// modifying the live Flowgraph object or any active running selection. Call it
// in a write transaction.
func PrepareFlowgraphRevision(
	ctx context.Context,
	ws world.WorldState,
	b bus.Bus,
	engineID, key string,
	request *PrepareFlowgraphRevisionRequest,
) (*PrepareFlowgraphRevisionResponse, error) {
	// Validate the prepared revision ID and ensure it does not already exist.
	preparedID := request.GetPreparedId()
	if err := ValidatePreparedRevisionID(preparedID); err != nil {
		return nil, err
	}
	prepKey := PreparedRevisionKey(key, preparedID)
	exists, err := ws.HasObject(ctx, prepKey)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errors.Errorf("prepared revision %q already exists for flowgraph %q", preparedID, key)
	}

	// Read the live graph and validate the candidate edit without mutating the live graph.
	previous, err := ReadFlowgraph(ctx, ws, key)
	if err != nil {
		return nil, err
	}
	candidate, err := ApplyFlowgraphEdit(ctx, ws, b, engineID, previous, request.GetEdit())
	if err != nil {
		return nil, err
	}

	// Store the immutable prepared revision object and link it from the Flowgraph.
	rev := &FlowgraphPreparedRevision{
		PreparedId:   preparedID,
		FlowgraphKey: key,
		BaseRevision: previous.GetRevision(),
		CallerId:     strings.TrimSpace(request.GetCallerId()),
		Summary:      strings.TrimSpace(request.GetSummary()),
		State:        candidate.GetState().CloneVT(),
		Placements:   clonePlacementsMap(candidate.GetPlacements()),
		CreatedAt:    timestamp.Now(),
	}
	created, _, err := world.CreateWorldObject(ctx, ws, prepKey, func(cursor *block.Cursor) error {
		cursor.SetBlock(rev, true)
		return nil
	})
	world.ReleaseObjectState(created)
	if err != nil {
		return nil, err
	}
	if err := world_types.SetObjectType(ctx, ws, prepKey, FlowgraphPreparedRevisionTypeID); err != nil {
		return nil, err
	}
	edge := world.NewGraphQuadWithKeys(key, PreparedRevisionPredicate, prepKey, "")
	if err := ws.SetGraphQuad(ctx, edge); err != nil {
		return nil, err
	}
	return &PrepareFlowgraphRevisionResponse{Revision: rev.CloneVT()}, nil
}

// ReadPreparedRevision reads one prepared revision for flowgraphKey, returning
// world.ErrObjectNotFound when absent.
func ReadPreparedRevision(
	ctx context.Context,
	ws world.WorldState,
	flowgraphKey, preparedID string,
) (*FlowgraphPreparedRevision, error) {
	// Validate the prepared revision ID and look up its World object.
	if err := ValidatePreparedRevisionID(preparedID); err != nil {
		return nil, err
	}
	prepKey := PreparedRevisionKey(flowgraphKey, preparedID)
	obj, found, err := ws.GetObject(ctx, prepKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, world.ErrObjectNotFound
	}

	// Verify the object type and decode the prepared revision block.
	if err := world_types.CheckObjectType(ctx, ws, prepKey, FlowgraphPreparedRevisionTypeID); err != nil {
		return nil, err
	}
	rev, err := s4wave_world.ReadWorldBlock[FlowgraphPreparedRevision](ctx, obj)
	if err != nil {
		return nil, err
	}
	if rev == nil {
		return nil, errors.Errorf("prepared revision %q block is empty", preparedID)
	}
	return rev, nil
}

// ListPreparedRevisions lists staged candidate revisions for flowgraphKey in
// deterministic prepared_id order alongside the current live revision.
func ListPreparedRevisions(
	ctx context.Context,
	ws world.WorldState,
	flowgraphKey string,
	includeWithdrawn bool,
) (*ListFlowgraphPreparedRevisionsResponse, error) {
	// Read the current live revision and every linked prepared revision edge.
	live, err := ReadFlowgraph(ctx, ws, flowgraphKey)
	if err != nil {
		return nil, err
	}
	edges, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(flowgraphKey, PreparedRevisionPredicate, "", ""), 0)
	if err != nil {
		return nil, err
	}

	// Decode each prepared revision, filtering withdrawn entries unless requested.
	revisions := make([]*FlowgraphPreparedRevision, 0, len(edges))
	for _, edge := range edges {
		prepKey, keyErr := world.GraphValueToKey(edge.GetObj())
		if keyErr != nil {
			return nil, errors.Wrap(keyErr, "prepared revision edge object")
		}
		obj, found, getErr := ws.GetObject(ctx, prepKey)
		if getErr != nil {
			world.ReleaseObjectState(obj)
			return nil, getErr
		}
		if !found {
			world.ReleaseObjectState(obj)
			continue
		}
		rev, readErr := s4wave_world.ReadWorldBlock[FlowgraphPreparedRevision](ctx, obj)
		world.ReleaseObjectState(obj)
		if readErr != nil {
			return nil, readErr
		}
		if rev == nil || (rev.GetWithdrawn() && !includeWithdrawn) {
			continue
		}
		revisions = append(revisions, rev)
	}
	slices.SortFunc(revisions, func(a, b *FlowgraphPreparedRevision) int {
		return cmp.Compare(a.GetPreparedId(), b.GetPreparedId())
	})
	return &ListFlowgraphPreparedRevisionsResponse{
		Revisions:      revisions,
		ActiveRevision: live.GetRevision(),
	}, nil
}

// WithdrawPreparedRevision marks a staged prepared revision withdrawn without
// mutating the live Flowgraph or any active run. Subsequent resumes targeting
// this prepared ID report it unavailable. Call it in a write transaction.
func WithdrawPreparedRevision(
	ctx context.Context,
	ws world.WorldState,
	flowgraphKey, preparedID string,
) (*WithdrawFlowgraphPreparedRevisionResponse, error) {
	// Validate the prepared revision ID and locate its World object.
	if err := ValidatePreparedRevisionID(preparedID); err != nil {
		return nil, err
	}
	prepKey := PreparedRevisionKey(flowgraphKey, preparedID)
	obj, found, err := ws.GetObject(ctx, prepKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, world.ErrObjectNotFound
	}
	if err := world_types.CheckObjectType(ctx, ws, prepKey, FlowgraphPreparedRevisionTypeID); err != nil {
		return nil, err
	}

	// Decode and persist the withdrawn flag idempotently.
	rev, err := s4wave_world.ReadWorldBlock[FlowgraphPreparedRevision](ctx, obj)
	if err != nil {
		return nil, err
	}
	if rev == nil {
		return nil, errors.Errorf("prepared revision %q block is empty", preparedID)
	}
	if !rev.GetWithdrawn() {
		next := rev.CloneVT()
		next.Withdrawn = true
		next.WithdrawnAt = timestamp.Now()
		_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(next, true)
			return nil
		})
		if err != nil {
			return nil, err
		}
		rev = next
	}
	return &WithdrawFlowgraphPreparedRevisionResponse{Revision: rev.CloneVT()}, nil
}

// _ is a type assertion.
var _ block.Block = (*FlowgraphPreparedRevision)(nil)
