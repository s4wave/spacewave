package s4wave_world

import (
	"context"

	"github.com/pkg/errors"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	"github.com/s4wave/spacewave/db/block/quad"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
)

// WorldState implements the World state operations over WorldStateResourceService.
type WorldState struct {
	// client adopts the Resources this wrapper's calls return.
	client   resource_client.ReferenceCreator
	ref      resource_client.ResourceRef
	service  SRPCWorldStateResourceServiceClient
	readOnly bool
}

// NewWorldState creates a new WorldState resource wrapper.
func NewWorldState(client resource_client.ReferenceCreator, ref resource_client.ResourceRef, readOnly bool) (*WorldState, error) {
	srpcClient, err := ref.GetClient()
	if err != nil {
		return nil, err
	}
	return &WorldState{
		client:   client,
		ref:      ref,
		service:  NewSRPCWorldStateResourceServiceClient(srpcClient),
		readOnly: readOnly,
	}, nil
}

// GetResourceRef returns the resource reference.
func (ws *WorldState) GetResourceRef() resource_client.ResourceRef {
	return ws.ref
}

// AccessTypedObject acquires a typed child through this World state's mount.
// The caller adopts the returned resource ID independently of this state.
func (ws *WorldState) AccessTypedObject(ctx context.Context, req *AccessTypedObjectRequest) (*AccessTypedObjectResponse, error) {
	// Open the RPC client belonging to this granting mount.
	client, err := ws.ref.GetClient()
	if err != nil {
		return nil, err
	}

	// Acquire the child and restore typed acquisition errors.
	return AccessTypedObject(ctx, NewSRPCTypedObjectResourceServiceClient(client), req)
}

// Release releases the resource reference.
func (ws *WorldState) Release() {
	ws.ref.Release()
}

// GetReadOnly returns if the transaction is read-only.
// Returns stored metadata without RPC call.
func (ws *WorldState) GetReadOnly() bool {
	return ws.readOnly
}

// GetSeqno returns the current sequence number of the world state.
// This is also the sequence number of the most recent change.
// Initializes at 0 for initial world state.
func (ws *WorldState) GetSeqno(ctx context.Context) (uint64, error) {
	resp, err := ws.service.GetSeqno(ctx, &GetSeqnoRequest{})
	if err != nil {
		return 0, err
	}
	return resp.Seqno, nil
}

// WaitSeqno waits for the world state sequence number to reach or exceed the specified value.
// Returns the seqno when the condition is reached.
// If seqno == 0, this might return immediately unconditionally.
func (ws *WorldState) WaitSeqno(ctx context.Context, seqno uint64) (uint64, error) {
	resp, err := ws.service.WaitSeqno(ctx, &WaitSeqnoRequest{Seqno: seqno})
	if err != nil {
		return 0, err
	}
	return resp.Seqno, nil
}

// BuildStorageCursor builds a cursor to the world storage with an empty ref.
// The cursor should be released independently of the Tx.
// Returns the resource ID of the created cursor.
func (ws *WorldState) BuildStorageCursor(ctx context.Context) (uint32, error) {
	resp, err := ws.service.BuildStorageCursor(ctx, &BuildStorageCursorRequest{})
	if err != nil {
		return 0, err
	}
	return resp.ResourceId, nil
}

// AccessWorldState builds a bucket lookup cursor with an optional ref.
// If the ref is empty, returns a cursor pointing to the root world state.
// Returns the resource ID of the created cursor.
func (ws *WorldState) AccessWorldState(ctx context.Context, ref *bucket.ObjectRef) (uint32, error) {
	resp, err := ws.service.AccessWorldState(ctx, &AccessWorldStateRequest{Ref: ref})
	if err != nil {
		return 0, err
	}
	return resp.ResourceId, nil
}

// OpenNestedWorld grants a read-only Engine over the nested World a typed
// outer object publishes. The Engine follows the object's revisions.
// Release the returned Engine independently of this World state.
func (ws *WorldState) OpenNestedWorld(ctx context.Context, key string) (*Engine, error) {
	// Open the nested World Engine through the outer object.
	resp, err := ws.service.OpenNestedWorld(ctx, &OpenNestedWorldRequest{ObjectKey: key})
	if err != nil {
		return nil, err
	}

	// Wrap the nested Engine resource and release it if construction fails.
	ref := ws.client.CreateResourceReference(resp.GetResourceId())
	nested, err := NewEngine(ws.client, ref)
	if err != nil {
		ref.Release()
		return nil, err
	}
	return nested, nil
}

// OpenOuterWorld grants the Engine of the enclosing Space under the same authority.
// Release the returned Engine independently of the nested state.
func (ws *WorldState) OpenOuterWorld(ctx context.Context) (*Engine, error) {
	// Request access to the enclosing Space Engine.
	resp, err := ws.service.OpenOuterWorld(ctx, &OpenOuterWorldRequest{})
	if err != nil {
		return nil, err
	}

	// Wrap the outer Engine resource and release it if construction fails.
	ref := ws.client.CreateResourceReference(resp.GetResourceId())
	outer, err := NewEngine(ws.client, ref)
	if err != nil {
		ref.Release()
		return nil, err
	}
	return outer, nil
}

// CreateObject creates a new object in the world with the specified key and initial data.
// Returns ErrObjectExists if the object already exists.
// Appends a OBJECT_SET change to the changelog.
// Returns an ObjectState resource for the created object.
func (ws *WorldState) CreateObject(ctx context.Context, key string, rootRef *bucket.ObjectRef) (world.ObjectState, error) {
	// Create the World object with its initial root reference.
	resp, err := ws.service.CreateObject(ctx, &CreateObjectRequest{
		ObjectKey:      key,
		RootRef:        rootRef,
		KnownErrorCode: KnownErrorCode,
	})
	if err != nil {
		return nil, err
	}
	if err := ErrorFromCodes(resp.GetErrorMessage(), resp.GetErrorCodes()); err != nil {
		return nil, err
	}

	// Wrap the created object resource and release it if construction fails.
	objRef := ws.client.CreateResourceReference(resp.ResourceId)
	obj, err := NewObjectState(ws.client, objRef, resp.ObjectKey)
	if err != nil {
		objRef.Release()
		return nil, err
	}
	return obj, nil
}

// GetObject retrieves an object from the world by its key.
// Returns (object, found, error).
func (ws *WorldState) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	// Look up the World object by its key.
	resp, err := ws.service.GetObject(ctx, &GetObjectRequest{ObjectKey: key})
	if err != nil {
		return nil, false, err
	}

	// Return a missing object without allocating a resource reference.
	if !resp.Found {
		return nil, false, nil
	}

	// Wrap the found object resource and release it if construction fails.
	objRef := ws.client.CreateResourceReference(resp.ResourceId)
	obj, err := NewObjectState(ws.client, objRef, resp.ObjectKey)
	if err != nil {
		objRef.Release()
		return nil, false, err
	}
	return obj, true, nil
}

// IterateObjects returns an iterator with the given object key prefix.
// The prefix is NOT clipped from the output keys.
// Keys are returned in sorted order.
// Returns the resource ID of the created iterator.
func (ws *WorldState) IterateObjects(ctx context.Context, prefix string, reversed bool) (uint32, error) {
	resp, err := ws.service.IterateObjects(ctx, &IterateObjectsRequest{
		Prefix:   prefix,
		Reversed: reversed,
	})
	if err != nil {
		return 0, err
	}
	return resp.ResourceId, nil
}

// RenameObject renames an object key and associated graph quads.
func (ws *WorldState) RenameObject(ctx context.Context, oldKey, newKey string, descendants bool) (world.ObjectState, error) {
	// Rename the World object and its associated graph quads.
	resp, err := ws.service.RenameObject(ctx, &RenameObjectRequest{
		OldObjectKey:   oldKey,
		NewObjectKey:   newKey,
		Descendants:    descendants,
		KnownErrorCode: KnownErrorCode,
	})
	if err != nil {
		return nil, err
	}
	if err := ErrorFromCodes(resp.GetErrorMessage(), resp.GetErrorCodes()); err != nil {
		return nil, err
	}

	// Wrap the renamed object resource and release it if construction fails.
	objRef := ws.client.CreateResourceReference(resp.ResourceId)
	obj, err := NewObjectState(ws.client, objRef, resp.ObjectKey)
	if err != nil {
		objRef.Release()
		return nil, err
	}
	return obj, nil
}

// DeleteObject removes an object and all associated graph quads from the world.
// Calls DeleteGraphObject internally.
// Returns (deleted, error). deleted=false if not found.
func (ws *WorldState) DeleteObject(ctx context.Context, key string) (bool, error) {
	resp, err := ws.service.DeleteObject(ctx, &DeleteObjectRequest{ObjectKey: key, KnownErrorCode: KnownErrorCode})
	if err != nil {
		return false, err
	}
	if err := ErrorFromCodes(resp.GetErrorMessage(), resp.GetErrorCodes()); err != nil {
		return false, err
	}
	return resp.Deleted, nil
}

// DeleteObjects removes a batch of objects and their graph quads in one
// DeleteObjectsBatch call. Deleted holds one flag per key, as
// world.WorldState.DeleteObjects documents.
func (ws *WorldState) DeleteObjects(ctx context.Context, keys []string) ([]bool, error) {
	// Send the whole batch in one request.
	resp, err := ws.service.DeleteObjectsBatch(ctx, &DeleteObjectsBatchRequest{ObjectKeys: keys, KnownErrorCode: KnownErrorCode})
	if err != nil {
		return nil, err
	}
	if err := ErrorFromCodes(resp.GetErrorMessage(), resp.GetErrorCodes()); err != nil {
		return nil, err
	}

	// Require one flag per requested key.
	return CheckDeleteObjectsResult(keys, resp.GetDeleted())
}

// CheckDeleteObjectsResult checks that a DeleteObjectsBatch reply holds one
// flag per requested key, normalizing an empty batch to an empty result.
func CheckDeleteObjectsResult(keys []string, deleted []bool) ([]bool, error) {
	// Refuse a reply that does not line up with the request.
	if len(deleted) != len(keys) {
		return nil, errors.Errorf("delete objects batch: %d results for %d keys", len(deleted), len(keys))
	}

	// Return a non-nil result for an empty batch.
	if deleted == nil {
		deleted = []bool{}
	}
	return deleted, nil
}

// SetGraphQuad adds or updates a quad in the graph store.
// Subject: must be an existing object IRI: <object-key>
// Predicate: a predicate string, e.g. IRI: <ref>
// Object: an object IRI: <object-key>, whose object may be written later
// If already exists, returns nil.
func (ws *WorldState) SetGraphQuad(ctx context.Context, q world.GraphQuad) error {
	protoQuad := &quad.Quad{
		Subject:   q.GetSubject(),
		Predicate: q.GetPredicate(),
		Obj:       q.GetObj(),
		Label:     q.GetLabel(),
	}
	resp, err := ws.service.SetGraphQuad(ctx, &SetGraphQuadRequest{Quad: protoQuad, KnownErrorCode: KnownErrorCode})
	if err != nil {
		return err
	}
	return ErrorFromCodes(resp.GetErrorMessage(), resp.GetErrorCodes())
}

// DeleteGraphQuad removes a specific quad from the graph store.
// Note: if quad did not exist, returns nil.
func (ws *WorldState) DeleteGraphQuad(ctx context.Context, q world.GraphQuad) error {
	protoQuad := &quad.Quad{
		Subject:   q.GetSubject(),
		Predicate: q.GetPredicate(),
		Obj:       q.GetObj(),
		Label:     q.GetLabel(),
	}
	resp, err := ws.service.DeleteGraphQuad(ctx, &DeleteGraphQuadRequest{Quad: protoQuad, KnownErrorCode: KnownErrorCode})
	if err != nil {
		return err
	}
	return ErrorFromCodes(resp.GetErrorMessage(), resp.GetErrorCodes())
}

// LookupGraphQuads searches for graph quads matching the specified filter criteria.
// If the filter fields are empty, matches any for that field.
// If not found, returns empty list.
// If limit is set, stops after finding that number of matching quads.
func (ws *WorldState) LookupGraphQuads(ctx context.Context, filter world.GraphQuad, limit uint32) ([]world.GraphQuad, error) {
	// Encode the graph filter and retrieve its matching quads.
	protoFilter := &quad.Quad{
		Subject:   filter.GetSubject(),
		Predicate: filter.GetPredicate(),
		Obj:       filter.GetObj(),
		Label:     filter.GetLabel(),
	}
	resp, err := ws.service.LookupGraphQuads(ctx, &LookupGraphQuadsRequest{
		Filter: protoFilter,
		Limit:  limit,
	})
	if err != nil {
		return nil, err
	}

	// Expose the returned quads through the World graph interface.
	quads := make([]world.GraphQuad, len(resp.Quads))
	for i, q := range resp.Quads {
		quads[i] = q
	}
	return quads, nil
}

// IterateGraphQuads calls cb with each quad matching filter. It streams from the collected lookup because the resource service has no streaming graph RPC.
func (ws *WorldState) IterateGraphQuads(ctx context.Context, filter world.GraphQuad, cb func(world.GraphQuad) error) error {
	quads, err := ws.LookupGraphQuads(ctx, filter, 0)
	if err != nil {
		return err
	}
	return world.IterateGraphQuadSlice(ctx, quads, cb)
}

// LookupGraphQuadsBatch searches for graph quads using bounded indexed filters.
func (ws *WorldState) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) ([][]world.GraphQuad, error) {
	// Encode each graph filter for the bounded batch query.
	protoFilters := make([]*quad.Quad, len(filters))
	for i, filter := range filters {
		protoFilters[i] = &quad.Quad{
			Subject:   filter.GetSubject(),
			Predicate: filter.GetPredicate(),
			Obj:       filter.GetObj(),
			Label:     filter.GetLabel(),
		}
	}

	// Retrieve the indexed graph matches for every filter.
	resp, err := ws.service.LookupGraphQuadsBatch(ctx, &LookupGraphQuadsBatchRequest{
		Filters:        protoFilters,
		LimitPerFilter: limitPerFilter,
	})
	if err != nil {
		return nil, err
	}

	// Convert each graph result while preserving its filter position.
	results := make([][]world.GraphQuad, len(resp.GetResults()))
	for i, result := range resp.GetResults() {
		// Expose this filter's quads through the World graph interface.
		quads := make([]world.GraphQuad, len(result.GetQuads()))
		for j, q := range result.GetQuads() {
			quads[j] = q
		}

		// Retain the converted matches at the corresponding filter position.
		results[i] = quads
	}
	return results, nil
}

// InspectObjectStorage reports how much of an object's block graph local
// storage holds and samples its missing blocks.
func (ws *WorldState) InspectObjectStorage(ctx context.Context, req *InspectObjectStorageRequest) (*InspectObjectStorageResponse, error) {
	return ws.service.InspectObjectStorage(ctx, req)
}

// ListObjectChangelog lists one page of the changelog entries that touch an
// object, newest first.
func (ws *WorldState) ListObjectChangelog(ctx context.Context, req *ListObjectChangelogRequest) (*ListObjectChangelogResponse, error) {
	return ws.service.ListObjectChangelog(ctx, req)
}

// ListGraphEdgeBuckets lists grouped inbound/outbound graph edge buckets.
func (ws *WorldState) ListGraphEdgeBuckets(ctx context.Context, query *world.GraphEdgeBucketQuery) ([]*world.GraphEdgeBucket, error) {
	// Request the grouped graph edges for the selected origins.
	req := GraphEdgeBucketQueryToProto(query)
	resp, err := ws.service.ListGraphEdgeBuckets(ctx, req)
	if err != nil {
		return nil, err
	}

	// Convert the returned edge buckets to World graph records.
	buckets := make([]*world.GraphEdgeBucket, len(resp.GetBuckets()))
	for i, bucket := range resp.GetBuckets() {
		// Convert the origin's outgoing edges to World graph quads.
		outgoing := make([]world.GraphQuad, len(bucket.GetOutgoing()))
		for j, q := range bucket.GetOutgoing() {
			outgoing[j] = q
		}

		// Convert the origin's incoming edges to World graph quads.
		incoming := make([]world.GraphQuad, len(bucket.GetIncoming()))
		for j, q := range bucket.GetIncoming() {
			incoming[j] = q
		}

		// Retain both edge directions and their truncation state for the origin.
		buckets[i] = &world.GraphEdgeBucket{
			OriginObjectKey:   bucket.GetOriginObjectKey(),
			Outgoing:          outgoing,
			Incoming:          incoming,
			OutgoingTruncated: bucket.GetOutgoingTruncated(),
			IncomingTruncated: bucket.GetIncomingTruncated(),
			CreationOrder:     bucket.GetCreationOrder(),
		}
	}
	return buckets, nil
}

// ListObjectsWithType returns one page of matching keys in graph-index order.
func (ws *WorldState) ListObjectsWithType(ctx context.Context, typeID, startAfter string, limit uint32) ([]string, bool, error) {
	resp, err := ws.service.ListObjectsWithType(ctx, &ListObjectsWithTypeRequest{
		TypeId:     typeID,
		StartAfter: startAfter,
		Limit:      limit,
	})
	if err != nil {
		return nil, false, err
	}
	return resp.GetObjectKeys(), resp.GetMore(), nil
}

// ListTypeCounts returns the number of objects of each type.
func (ws *WorldState) ListTypeCounts(ctx context.Context) ([]*world.TypeCount, error) {
	resp, err := ws.service.ListTypeCounts(ctx, &ListTypeCountsRequest{})
	if err != nil {
		return nil, err
	}
	return TypeCountsFromEntries(resp.GetTypeCounts()), nil
}

// GetObjectRootRefsBatch returns root references for object keys.
func (ws *WorldState) GetObjectRootRefsBatch(ctx context.Context, keys []string) ([]*world.ObjectRootRef, error) {
	// Retrieve the root references for the requested World objects.
	resp, err := ws.service.GetObjectRootRefsBatch(ctx, &GetObjectRootRefsBatchRequest{
		ObjectKeys: keys,
	})
	if err != nil {
		return nil, err
	}

	// Clone the returned roots into independent World object records.
	refs := make([]*world.ObjectRootRef, len(resp.GetRootRefs()))
	for i, ref := range resp.GetRootRefs() {
		refs[i] = &world.ObjectRootRef{
			ObjectKey: ref.GetObjectKey(),
			RootRef:   ref.GetRootRef().Clone(),
			Rev:       ref.GetRev(),
			ModSeqno:  ref.GetModSeqno(),
			Exists:    ref.GetExists(),
		}
	}
	return refs, nil
}

// ForEachObjectBodyPage calls cb with each page of serialized object bodies.
// The callback must finish with the page before the next RPC response is read.
func (ws *WorldState) ForEachObjectBodyPage(
	ctx context.Context,
	keys []string,
	cb func([]*world.ObjectBody) error,
) error {
	return ForEachObjectBodyPage(ctx, ws.service, keys, cb)
}

// GetObjectBodiesBatch returns serialized object bodies for object keys.
func (ws *WorldState) GetObjectBodiesBatch(ctx context.Context, keys []string) ([]*world.ObjectBody, error) {
	return GetObjectBodiesBatch(ctx, ws.service, keys)
}

// QueryGraphPath executes a bounded server-side graph path query.
func (ws *WorldState) QueryGraphPath(ctx context.Context, query *world.GraphPathQuery) (*world.GraphPathQueryResult, error) {
	// Encode the graph path query and validate its directions.
	req, err := GraphPathQueryToProto(query)
	if err != nil {
		return nil, err
	}

	// Open the server resource that pages through the graph path result.
	resp, err := ws.service.QueryGraphPath(ctx, req)
	if err != nil {
		return nil, err
	}

	// Adopt the graph query resource and close it when collection finishes.
	ref := ws.client.CreateResourceReference(resp.GetResourceId())
	defer ref.Release()
	srpcClient, err := ref.GetClient()
	if err != nil {
		return nil, err
	}
	service := NewSRPCGraphPathQueryResourceServiceClient(srpcClient)
	defer service.Close(ctx, &CloseGraphPathQueryRequest{})

	// Collect the graph path pages until the server marks the result complete.
	result := &world.GraphPathQueryResult{}
	for {
		// Read the next page from the graph query resource.
		page, err := service.Next(ctx, &NextGraphPathQueryRequest{})
		if err != nil {
			return nil, err
		}

		// Accumulate the page's object keys and quads in the graph result.
		result.ObjectKeys = append(result.ObjectKeys, page.GetObjectKeys()...)
		for _, q := range page.GetQuads() {
			result.Quads = append(result.Quads, q)
		}

		// Return the graph result after its final page.
		if page.GetDone() {
			return result, nil
		}
	}
}

// DeleteGraphObject removes all graph quads that reference the specified object key.
// Note: objectKey should be the object key, NOT the object key <iri> format.
func (ws *WorldState) DeleteGraphObject(ctx context.Context, objectKey string) error {
	resp, err := ws.service.DeleteGraphObject(ctx, &DeleteGraphObjectRequest{ObjectKey: objectKey, KnownErrorCode: KnownErrorCode})
	if err != nil {
		return err
	}
	return ErrorFromCodes(resp.GetErrorMessage(), resp.GetErrorCodes())
}

// ApplyWorldOp applies a batch operation at the world level.
// The handling of the operation is operation-type specific.
// Returns (seqno, sysErr, err).
// If nil is returned for the error, implies success.
// If sysErr is set, the error is treated as a transient system error.
func (ws *WorldState) ApplyWorldOp(ctx context.Context, opTypeID string, opData []byte, opSender string) (uint64, bool, error) {
	resp, err := ws.service.ApplyWorldOp(ctx, &ApplyWorldOpRequest{
		OpTypeId:       opTypeID,
		OpData:         opData,
		OpSender:       opSender,
		KnownErrorCode: KnownErrorCode,
	})
	if err != nil {
		return 0, false, err
	}
	if err := resp.GetError(); err != nil {
		return 0, false, err
	}
	return resp.Seqno, resp.SysErr, nil
}

// GraphPathQueryToProto converts a GraphPathQuery to its wire request.
func GraphPathQueryToProto(query *world.GraphPathQuery) (*QueryGraphPathRequest, error) {
	// Encode an absent graph path query as an empty request.
	if query == nil {
		return &QueryGraphPathRequest{}, nil
	}

	// Validate and encode every graph traversal step.
	steps := make([]*GraphPathStep, len(query.Steps))
	for i, step := range query.Steps {
		// Translate the traversal direction or reject an unsupported direction.
		dir, err := graphPathDirectionToProto(step.Direction)
		if err != nil {
			return nil, err
		}

		// Preserve the step's predicate and limit in its wire record.
		steps[i] = &GraphPathStep{
			Direction: dir,
			Predicate: step.Predicate,
			Limit:     step.Limit,
		}
	}

	return &QueryGraphPathRequest{
		StartKeys:    query.StartKeys,
		Steps:        steps,
		ResultLimit:  query.ResultLimit,
		IncludeQuads: query.IncludeQuads,
		PageSize:     query.ResultLimit,
	}, nil
}

func graphPathDirectionToProto(dir world.GraphPathDirection) (GraphPathDirection, error) {
	switch dir {
	case world.GraphPathDirectionOut:
		return GraphPathDirection_GRAPH_PATH_DIRECTION_OUT, nil
	case world.GraphPathDirectionIn:
		return GraphPathDirection_GRAPH_PATH_DIRECTION_IN, nil
	case world.GraphPathDirectionBoth:
		return GraphPathDirection_GRAPH_PATH_DIRECTION_BOTH, nil
	default:
		return 0, world.ErrGraphPathDirection
	}
}

// GraphEdgeBucketQueryToProto converts a GraphEdgeBucketQuery to its wire request.
func GraphEdgeBucketQueryToProto(query *world.GraphEdgeBucketQuery) *ListGraphEdgeBucketsRequest {
	if query == nil {
		return &ListGraphEdgeBucketsRequest{}
	}
	return &ListGraphEdgeBucketsRequest{
		OriginObjectKeys: query.OriginObjectKeys,
		Predicate:        query.Predicate,
		LimitPerOrigin:   query.LimitPerOrigin,
		Direction:        graphEdgeBucketDirectionToProto(query.Direction),
		After:            query.After,
		Reverse:          query.Reverse,
	}
}

func graphEdgeBucketDirectionToProto(dir world.GraphEdgeBucketDirection) GraphEdgeBucketDirection {
	switch dir {
	case world.GraphEdgeBucketDirectionOut:
		return GraphEdgeBucketDirection_GRAPH_EDGE_BUCKET_DIRECTION_OUT
	case world.GraphEdgeBucketDirectionIn:
		return GraphEdgeBucketDirection_GRAPH_EDGE_BUCKET_DIRECTION_IN
	case world.GraphEdgeBucketDirectionBoth:
		return GraphEdgeBucketDirection_GRAPH_EDGE_BUCKET_DIRECTION_BOTH
	default:
		return GraphEdgeBucketDirection_GRAPH_EDGE_BUCKET_DIRECTION_UNSPECIFIED
	}
}
