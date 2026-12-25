package space_migration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_canvas_world "github.com/s4wave/spacewave/sdk/canvas/world"
)

// PlannerInput describes the source and destination Worlds and read-only
// preview inputs.
type PlannerInput struct {
	SourceSpaceID       string
	DestinationSpaceID  string
	Source              world.WorldState
	Destination         world.WorldState
	Operation           MigrationOperation
	SelectedObjectKeys  []string
	DestinationCapacity uint64
	CapacityKnown       bool
	// CollisionResolutions carries typed choices keyed by source object key.
	CollisionResolutions map[string]MigrationConflictResolution
}

// Planner builds immutable, read-only migration previews.
type Planner struct {
	registry *Registry
}

// NewPlanner constructs a planner using the supplied migration registry.
func NewPlanner(registry *Registry) *Planner {
	return &Planner{registry: registry}
}

// Plan scans both Worlds and returns a deterministic preview.
func (p *Planner) Plan(ctx context.Context, input *PlannerInput) (*MigrationPreview, error) {
	// Validate planner inputs and normalize the requested migration operation.
	if p == nil || p.registry == nil {
		return nil, errors.New("migration registry is required")
	}
	if input == nil || input.Source == nil || input.Destination == nil {
		return nil, errors.New("source and destination Worlds are required")
	}
	if input.SourceSpaceID == "" || input.DestinationSpaceID == "" {
		return nil, errors.New("source and destination Space IDs are required")
	}
	if input.SourceSpaceID == input.DestinationSpaceID {
		return nil, errors.New("source and destination Space IDs must differ")
	}
	operation := normalizeOperation(input.Operation)
	if !supportedOperation(operation) {
		return nil, errors.Wrapf(ErrUnknownOperation, "%d", input.Operation)
	}

	// Read source and destination revisions for the preview.
	sourceRevision, err := input.Source.GetSeqno(ctx)
	if err != nil {
		return nil, err
	}
	destinationRevision, err := input.Destination.GetSeqno(ctx)
	if err != nil {
		return nil, err
	}

	// Scan both Worlds into object descriptors.
	objects, err := scanWorld(ctx, input.Source)
	if err != nil {
		return nil, err
	}
	destination, err := scanWorld(ctx, input.Destination)
	if err != nil {
		return nil, err
	}

	// Resolve the block-store identities used by each World.
	sourceBlockStoreID, err := owningBlockStoreID(ctx, input.Source, objects, "source")
	if err != nil {
		return nil, err
	}
	destinationBlockStoreID, err := owningBlockStoreID(ctx, input.Destination, destination, "destination")
	if err != nil {
		return nil, err
	}

	// Initialize the closure and its diagnostics.
	selected := selectClosure(input.SelectedObjectKeys, objects)
	blockers := make([]*MigrationBlocker, 0)
	conflicts := make([]*MigrationConflict, 0)
	closure := make(map[string]struct{}, len(selected))
	queue := slices.Clone(selected)

	// Traverse selected objects and collect dependency closure diagnostics.
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		if _, exists := closure[key]; exists {
			continue
		}
		object := objects[key]
		if object == nil {
			blockers = append(blockers, &MigrationBlocker{
				Code:       "missing-dependency",
				ObjectKeys: []string{key},
				Detail:     "dependency is not present in the source World",
			})
			continue
		}
		closure[key] = struct{}{}
		if err := describeObject(ctx, object, objects); err != nil {
			return nil, err
		}
		handler := p.registry.Lookup(object.ObjectType)
		if handler == nil || handler.Classification() == ClassificationUnclassified {
			detail := "ObjectType has no migration classification"
			if handler != nil {
				detail = "ObjectType is explicitly unclassified"
			}
			blockers = append(blockers, &MigrationBlocker{
				Code:       "unclassified-type",
				ObjectType: object.ObjectType,
				ObjectKeys: []string{object.ObjectKey},
				Detail:     detail,
			})
			continue
		}
		if handler.Classification() == ClassificationNonMigratable {
			blockers = append(blockers, &MigrationBlocker{
				Code:       "non-migratable-type",
				ObjectType: object.ObjectType,
				ObjectKeys: []string{object.ObjectKey},
				Detail:     "ObjectType is not migratable",
			})
			continue
		}
		inspection, err := handler.Inspect(ctx, object)
		if err != nil {
			code := "invalid-references"
			if errors.Is(err, ErrPayloadSchemaRefused) {
				code = "payload-schema-refused"
			}
			blockers = append(blockers, &MigrationBlocker{
				Code:       code,
				ObjectType: object.ObjectType,
				ObjectKeys: []string{object.ObjectKey},
				Detail:     err.Error(),
			})
			continue
		}
		object.Dependencies = append(object.Dependencies, inspection.Dependencies...)
		slices.Sort(object.Dependencies)
		object.Dependencies = slices.Compact(object.Dependencies)
		object.References = slices.Clone(inspection.References)
		object.ExternalReferences = slices.Clone(inspection.ExternalReferences)
		for _, dependency := range object.Dependencies {
			if dependency != "" {
				queue = append(queue, dependency)
			}
		}
		for _, external := range inspection.ExternalReferences {
			conflicts = append(conflicts, &MigrationConflict{
				Kind:       MigrationConflictKind_MIGRATION_CONFLICT_KIND_EXTERNAL_REFERENCE,
				ObjectKey:  object.ObjectKey,
				ObjectType: object.ObjectType,
				Detail:     external,
			})
		}
	}

	// Sort the closure.
	closureKeys := make([]string, 0, len(closure))
	for key := range closure {
		closureKeys = append(closureKeys, key)
	}
	slices.Sort(closureKeys)

	// Read the types of the destination objects the closure collides with.
	for _, key := range closureKeys {
		if object := destination[key]; object != nil {
			if object.ObjectType, err = world_types.GetObjectType(ctx, object.World, key); err != nil {
				return nil, err
			}
		}
	}

	// Initialize the identity mappings.
	mapping := NewIdentityMap()
	mapping.SpaceIDs[input.SourceSpaceID] = input.DestinationSpaceID
	mapping.BlockStoreIDs[sourceBlockStoreID] = destinationBlockStoreID
	canvasCombineKeys := make(map[string]bool)

	// Detect Canvas collisions that support identity combination.
	for _, key := range closureKeys {
		object := objects[key]
		destinationObject := destination[key]
		if operation == MigrationOperation_MIGRATION_OPERATION_MERGE &&
			object.ObjectType == s4wave_canvas_world.CanvasTypeID &&
			destinationObject != nil &&
			destinationObject.ObjectType == s4wave_canvas_world.CanvasTypeID &&
			input.CollisionResolutions[key] == MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_COMBINE {
			canvasCombineKeys[key] = true
		}
	}

	// Translate each object's typed references into destination identities.
	for _, key := range closureKeys {
		mapping.ObjectKeys[key] = key
		object := objects[key]
		for _, reference := range object.References {
			switch reference.Kind {
			case ReferenceNestedSharedObject:
				if reference.Value != "" {
					mapping.NestedSharedObjects[reference.Value] = DeterministicIdentity(input.DestinationSpaceID, "nested-shared-object", reference.Value)
				}
			case ReferenceCanvasNode:
				if canvasCombineKeys[key] && reference.Value != "" {
					mapping.CanvasNodes[reference.Value] = DeterministicIdentity(input.DestinationSpaceID, "canvas-node", reference.Value)
				}
			case ReferenceBlockStore:
				if reference.Value != sourceBlockStoreID {
					blockers = append(blockers, &MigrationBlocker{
						Code:       "block-store-mismatch",
						ObjectType: object.ObjectType,
						ObjectKeys: []string{key},
						Detail:     "typed block-store reference does not belong to the source World",
					})
					continue
				}
				mapping.BlockStoreIDs[reference.Value] = destinationBlockStoreID
			}
		}
	}

	// Resolve destination-key collisions and record blockers.
	for _, key := range closureKeys {
		object := objects[key]
		destinationObject := destination[key]
		resolution := input.CollisionResolutions[key]
		canvasCollision := operation == MigrationOperation_MIGRATION_OPERATION_MERGE &&
			object.ObjectType == s4wave_canvas_world.CanvasTypeID &&
			destinationObject != nil &&
			destinationObject.ObjectType == s4wave_canvas_world.CanvasTypeID
		if destinationObject != nil {
			if destinationObject.ObjectType == object.ObjectType &&
				destinationObject.RootDigest == object.RootDigest &&
				resolution != MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_COMBINE {
				conflicts = append(conflicts, &MigrationConflict{
					Kind:       MigrationConflictKind_MIGRATION_CONFLICT_KIND_OBJECT_KEY,
					ObjectKey:  key,
					ObjectType: object.ObjectType,
					Detail:     "destination object is semantically identical; default is deduplicate",
					Resolution: MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_DEDUPLICATE,
				})
				continue
			}
			suggested := collisionSuggestion(key, input.SourceSpaceID)
			conflicts = append(conflicts, &MigrationConflict{
				Kind:               MigrationConflictKind_MIGRATION_CONFLICT_KIND_OBJECT_KEY,
				ObjectKey:          key,
				ObjectType:         object.ObjectType,
				SuggestedKey:       suggested,
				Detail:             "destination keeps its object; an explicit rename/replace choice is required",
				Resolution:         resolution,
				ResolutionRequired: resolution == MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_UNSPECIFIED && operation != MigrationOperation_MIGRATION_OPERATION_COPY && operation != MigrationOperation_MIGRATION_OPERATION_SPLIT,
			})
			if operation == MigrationOperation_MIGRATION_OPERATION_COPY || operation == MigrationOperation_MIGRATION_OPERATION_SPLIT {
				blockers = append(blockers, &MigrationBlocker{Code: "object-key-collision", ObjectType: object.ObjectType, ObjectKeys: []string{key}, Detail: "Copy preserves Space-local object keys and cannot overwrite destination state"})
				continue
			}
			switch resolution {
			case MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_RENAME:
				mapping.ObjectKeys[key] = suggested
			case MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_REPLACE,
				MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_KEEP_DESTINATION,
				MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_COMBINE:
				if resolution == MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_COMBINE && !canvasCollision {
					blockers = append(blockers, &MigrationBlocker{Code: "invalid-collision-resolution", ObjectType: object.ObjectType, ObjectKeys: []string{key}, Detail: "combine is only valid for a same-key Canvas merge collision"})
				}
			case MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_UNSPECIFIED:
				blockers = append(blockers, &MigrationBlocker{Code: "collision-resolution-required", ObjectType: object.ObjectType, ObjectKeys: []string{key}, Detail: "destination collision requires an explicit typed resolution"})
			default:
				blockers = append(blockers, &MigrationBlocker{Code: "invalid-collision-resolution", ObjectType: object.ObjectType, ObjectKeys: []string{key}, Detail: "collision resolution is not recognized"})
			}
		} else if resolution == MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_COMBINE {
			blockers = append(blockers, &MigrationBlocker{Code: "invalid-collision-resolution", ObjectType: object.ObjectType, ObjectKeys: []string{key}, Detail: "combine is only valid for a same-key Canvas merge collision"})
		}
		if canvasCollision {
			conflicts = append(conflicts, &MigrationConflict{
				Kind:               MigrationConflictKind_MIGRATION_CONFLICT_KIND_OBJECT_KEY,
				ObjectKey:          key,
				ObjectType:         object.ObjectType,
				Detail:             "Canvas node identities may be combined or preserved by the typed object-key resolution",
				Resolution:         resolution,
				ResolutionRequired: resolution == MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_UNSPECIFIED,
			})
		}
	}

	// Expand renamed parent keys to their dependent child keys. A parent key
	// sorts before its children, so its own expansion is already mapped.
	for _, key := range closureKeys {
		if mapping.ObjectKeys[key] != key {
			continue
		}
		if parent, renamed := renamedParent(mapping.ObjectKeys, key); parent != "" {
			mapping.ObjectKeys[key] = renamed + key[len(parent):]
		}
	}

	// Detect duplicate destination keys and populate graph IRIs.
	seenDestinationKeys := make(map[string]string, len(closureKeys))
	for _, key := range closureKeys {
		destinationKey := mapping.ObjectKeys[key]
		if previous, exists := seenDestinationKeys[destinationKey]; exists && previous != key {
			blockers = append(blockers, &MigrationBlocker{
				Code:       "object-key-collision",
				ObjectKeys: []string{previous, key},
				Detail:     "two source objects map to the same destination key",
			})
		}
		seenDestinationKeys[destinationKey] = key
		if destination[destinationKey] != nil && destinationKey != key {
			blockers = append(blockers, &MigrationBlocker{
				Code:       "object-key-collision",
				ObjectKeys: []string{key},
				Detail:     "mapped destination key is already occupied",
			})
		}
	}
	for source, destinationKey := range mapping.ObjectKeys {
		mapping.GraphIRIs[source] = destinationKey
		mapping.GraphIRIs["<"+source+">"] = "<" + destinationKey + ">"
	}

	// Assemble deterministic identity-mapping records.
	identityMappings := make([]*MigrationIdentityMapping, 0)
	for _, key := range closureKeys {
		identityMappings = append(identityMappings, &MigrationIdentityMapping{
			Kind:        MigrationReferenceKind_MIGRATION_REFERENCE_KIND_OBJECT_KEY,
			Source:      key,
			Destination: mapping.ObjectKeys[key],
		})
	}
	appendIdentityMappings(&identityMappings, MigrationReferenceKind_MIGRATION_REFERENCE_KIND_BLOCK_STORE, mapping.BlockStoreIDs)
	appendIdentityMappings(&identityMappings, MigrationReferenceKind_MIGRATION_REFERENCE_KIND_NESTED_SHARED_OBJECT, mapping.NestedSharedObjects)
	appendIdentityMappings(&identityMappings, MigrationReferenceKind_MIGRATION_REFERENCE_KIND_CANVAS_NODE, mapping.CanvasNodes)
	appendIdentityMappings(&identityMappings, MigrationReferenceKind_MIGRATION_REFERENCE_KIND_GRAPH_IRI, mapping.GraphIRIs)
	slices.SortStableFunc(identityMappings, compareIdentityMappings)

	// Assemble planned object metadata.
	planObjects := make([]*MigrationObject, 0, len(closureKeys))
	for _, key := range closureKeys {
		object := objects[key]
		planObjects = append(planObjects, &MigrationObject{
			ObjectKey:    object.ObjectKey,
			ObjectType:   object.ObjectType,
			Revision:     object.Revision,
			RootDigest:   object.RootDigest,
			LogicalBytes: object.LogicalBytes,
		})
	}

	// Rewrite migratable objects against the destination identity map.
	for _, key := range closureKeys {
		object := objects[key]
		handler := p.registry.Lookup(object.ObjectType)
		if handler == nil || handler.Classification() == ClassificationUnclassified || handler.Classification() == ClassificationNonMigratable {
			continue
		}
		if _, err := handler.Rewrite(ctx, object, mapping); err != nil {
			blockers = append(blockers, &MigrationBlocker{
				Code:       "rewrite-failed",
				ObjectType: object.ObjectType,
				ObjectKeys: []string{object.ObjectKey},
				Detail:     err.Error(),
			})
		}
	}

	// Sum logical bytes and apply capacity blockers.
	logicalBytes := uint64(0)
	logicalOverflow := false
	for _, key := range closureKeys {
		object := objects[key]
		if !object.LogicalBytesKnown {
			blockers = append(blockers, &MigrationBlocker{Code: "logical-size-unavailable", ObjectKeys: []string{key}, Detail: "the immutable block-store DAG size provider could not provide a logical byte total"})
			continue
		}
		size := object.LogicalBytes
		if ^uint64(0)-logicalBytes < size {
			logicalOverflow = true
			break
		}
		logicalBytes += size
	}
	if logicalOverflow {
		blockers = append(blockers, &MigrationBlocker{Code: "logical-size-overflow", Detail: "estimated logical bytes exceed the supported capacity range"})
	}
	if input.CapacityKnown && input.DestinationCapacity < logicalBytes {
		blockers = append(blockers, &MigrationBlocker{Code: "destination-capacity", Detail: "available destination capacity is below the estimated logical bytes"})
	}

	// Sort diagnostics and choose the terminal preview state.
	slices.SortStableFunc(blockers, compareBlockers)
	slices.SortStableFunc(conflicts, compareConflicts)
	result := &MigrationTerminalResult{State: MigrationTerminalState_MIGRATION_TERMINAL_STATE_PREVIEW_READY}
	if len(blockers) > 0 {
		result.State = MigrationTerminalState_MIGRATION_TERMINAL_STATE_BLOCKED
		result.Code = "preview-blocked"
		result.Detail = blockerDetail(blockers[0])
	}

	// Assemble the preview and compute its digest.
	preview := &MigrationPreview{
		Operation:           operation,
		SourceSpaceId:       input.SourceSpaceID,
		DestinationSpaceId:  input.DestinationSpaceID,
		SourceRevision:      sourceRevision,
		DestinationRevision: destinationRevision,
		Objects:             planObjects,
		IdentityMappings:    identityMappings,
		Conflicts:           conflicts,
		Blockers:            blockers,
		Progress:            &MigrationProgress{ObjectsSeen: uint64(len(objects)), ObjectsPlanned: uint64(len(closureKeys)), LogicalBytes: logicalBytes},
		Result:              result,
		DestinationCapacity: input.DestinationCapacity,
		CapacityKnown:       input.CapacityKnown,
	}
	preview.Digest = digestPreview(preview)

	// Return a blocked preview or the ready preview.
	if len(blockers) > 0 {
		if input.CapacityKnown && input.DestinationCapacity < logicalBytes {
			return preview, errors.Wrap(ErrCapacityInsufficient, result.Detail)
		}
		return preview, errors.Wrap(ErrPlanBlocked, result.Detail)
	}
	return preview, nil
}

// VerifyFresh rejects a preview if either World changed after planning.
func (p *Planner) VerifyFresh(ctx context.Context, input *PlannerInput, preview *MigrationPreview) error {
	// Require both Worlds and the preview before checking freshness.
	if input == nil || input.Source == nil || input.Destination == nil || preview == nil {
		return errors.New("source, destination, and preview are required")
	}

	// Read the current source and destination World revisions.
	sourceRevision, err := input.Source.GetSeqno(ctx)
	if err != nil {
		return err
	}
	destinationRevision, err := input.Destination.GetSeqno(ctx)
	if err != nil {
		return err
	}

	// Verify the preview Space identities, operation, and capacity preflight.
	if input.SourceSpaceID != preview.SourceSpaceId || input.DestinationSpaceID != preview.DestinationSpaceId {
		return errors.Wrap(ErrStalePlan, "preview Space identities do not match the current request")
	}
	if normalizeOperation(input.Operation) != preview.Operation {
		return errors.Wrap(ErrStalePlan, "preview operation does not match the current request")
	}
	if input.CapacityKnown != preview.CapacityKnown || input.DestinationCapacity != preview.DestinationCapacity {
		return errors.Wrap(ErrStalePlan, "preview capacity preflight does not match the current request")
	}

	// Verify the preview revisions and content digest remain unchanged, which
	// decides a stale preview without reading either World's objects.
	if sourceRevision != preview.SourceRevision || destinationRevision != preview.DestinationRevision {
		return errors.Wrapf(ErrStalePlan, "source revision %d/%d destination revision %d/%d", sourceRevision, preview.SourceRevision, destinationRevision, preview.DestinationRevision)
	}
	if preview.Digest != digestPreview(preview) {
		return errors.Wrap(ErrStalePlan, "preview digest does not match its contents")
	}

	// List the current source and destination World objects.
	sourceObjects, err := scanWorld(ctx, input.Source)
	if err != nil {
		return err
	}
	destinationObjects, err := scanWorld(ctx, input.Destination)
	if err != nil {
		return err
	}

	// Resolve the current source and destination block-store identities.
	sourceStore, err := owningBlockStoreID(ctx, input.Source, sourceObjects, "source")
	if err != nil {
		return errors.Wrap(ErrStalePlan, err.Error())
	}
	destinationStore, err := owningBlockStoreID(ctx, input.Destination, destinationObjects, "destination")
	if err != nil {
		return errors.Wrap(ErrStalePlan, err.Error())
	}

	// Verify the preview maps the current owning block stores.
	foundStoreMapping := false
	for _, identity := range preview.IdentityMappings {
		if identity != nil && identity.Kind == MigrationReferenceKind_MIGRATION_REFERENCE_KIND_BLOCK_STORE && identity.Source == sourceStore {
			foundStoreMapping = identity.Destination == destinationStore
			break
		}
	}
	if !foundStoreMapping {
		return errors.Wrap(ErrStalePlan, "block-store identities do not match the preview")
	}
	return nil
}

// scanWorld lists the objects of ws by key, leaving out the type objects. It
// reads each object's record alone. describeObject reads the rest of the
// objects a plan holds.
func scanWorld(ctx context.Context, ws world.WorldState) (map[string]*ObjectDescriptor, error) {
	// Open the World object iterator and collect object descriptors.
	objects := make(map[string]*ObjectDescriptor)
	iterator := ws.IterateObjects(ctx, "", false)
	defer iterator.Close()
	for iterator.Next() {
		key := iterator.Key()
		if strings.HasPrefix(key, world_types.TypesPrefix) {
			continue
		}
		objectState, found, err := ws.GetObject(ctx, key)
		if err != nil {
			world.ReleaseObjectState(objectState)
			return nil, err
		}
		if !found {
			continue
		}
		root, revision, err := objectState.GetRootRef(ctx)
		world.ReleaseObjectState(objectState)
		if err != nil {
			return nil, err
		}
		object := &ObjectDescriptor{ObjectKey: key, Revision: revision, World: ws, root: root}
		if root != nil {
			object.RootDigest = root.MarshalString()
			object.BlockStoreID = root.GetBucketId()
		}
		objects[key] = object
	}

	// Require the World object scan to finish without iterator errors.
	if err := iterator.Err(); err != nil {
		return nil, err
	}
	return objects, nil
}

// describeObject reads the type, logical size and graph references of object,
// one of the scanned objects, and adds the scanned objects its graph references
// reach to its dependencies. It walks every block of the object.
func describeObject(ctx context.Context, object *ObjectDescriptor, objects map[string]*ObjectDescriptor) error {
	// Read the type and measure the object's blocks.
	typeID, err := world_types.GetObjectType(ctx, object.World, object.ObjectKey)
	if err != nil {
		return err
	}
	object.ObjectType = typeID
	object.LogicalBytes, object.LogicalBytesKnown = logicalSizeForRef(ctx, object.World, object.root)

	// Collect the graph references and the dependencies they reference.
	quads, err := object.World.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(object.ObjectKey, "", "", ""), 0)
	if err != nil {
		return errors.Wrapf(err, "scan graph for %s", object.ObjectKey)
	}
	for _, quad := range quads {
		if quad == nil {
			continue
		}
		object.GraphReferences = append(object.GraphReferences, quad.GetSubject(), quad.GetPredicate(), quad.GetObj(), quad.GetLabel())
		for _, value := range []string{quad.GetSubject(), quad.GetObj(), quad.GetLabel()} {
			objKey := strings.Trim(value, "<>")
			if _, exists := objects[objKey]; exists {
				object.Dependencies = append(object.Dependencies, objKey)
			}
		}
	}
	return nil
}

// renamedParent returns the nearest parent key of key that objectKeys maps to
// another key, and that key, or two empty strings. It costs one lookup per key
// segment.
func renamedParent(objectKeys map[string]string, key string) (source, destination string) {
	for end := strings.LastIndexByte(key, '/'); end > 0; end = strings.LastIndexByte(key[:end], '/') {
		parent := key[:end]
		if mapped, ok := objectKeys[parent]; ok && mapped != parent {
			return parent, mapped
		}
	}
	return "", ""
}

func logicalSizeForRef(ctx context.Context, ws world.WorldState, root *bucket.ObjectRef) (uint64, bool) {
	if root.GetRootRef().GetEmpty() {
		return 0, false
	}
	var total uint64
	err := ws.AccessWorldState(ctx, root, func(cursor *bucket_lookup.Cursor) error {
		// Start over on a replay.
		total = 0
		return bucket_lookup.WalkObjectBlocks(ctx, bucket_lookup.NewWalkObjectBlocksWithRef(root.GetRootRef(), nil), func(entry *bucket_lookup.WalkObjectBlocksEntry) (bool, error) {
			// Ignore absent DAG entries and propagate block read failures.
			if entry == nil {
				return true, nil
			}
			if entry.Err != nil {
				return false, entry.Err
			}
			if !entry.Found || entry.IsSubBlock {
				return true, nil
			}

			// Accumulate the DAG entry size without overflowing the total.
			dataLen := uint64(len(entry.Data))
			if dataLen == 0 {
				dataLen = uint64(len(entry.XfrmData))
			}
			if ^uint64(0)-total < dataLen {
				return false, errors.New("logical DAG size overflow")
			}
			total += dataLen
			return true, nil
		}, cursor.GetBlockStore(), cursor.GetTransformer(), 0, false)
	})
	return total, err == nil
}

func owningBlockStoreID(ctx context.Context, ws world.WorldState, objects map[string]*ObjectDescriptor, label string) (string, error) {
	// Read and require the World owning block-store identity.
	var ownerID string
	if err := ws.AccessWorldState(ctx, nil, func(cursor *bucket_lookup.Cursor) error {
		if cursor != nil && cursor.GetRef() != nil {
			ownerID = cursor.GetRef().GetBucketId()
		}
		return nil
	}); err != nil {
		return "", errors.Wrapf(err, "read %s World block-store identity", label)
	}
	if ownerID == "" {
		return "", errors.Errorf("%s World has no block-store identity", label)
	}

	// Verify every object belongs to the World owning block store.
	for key, object := range objects {
		if object == nil || object.BlockStoreID == "" {
			continue
		}
		if object.BlockStoreID != ownerID {
			return "", errors.Errorf("%s World object %s belongs to block store %s, not owning store %s", label, key, object.BlockStoreID, ownerID)
		}
	}
	return ownerID, nil
}

func selectClosure(selected []string, source map[string]*ObjectDescriptor) []string {
	if len(selected) == 0 {
		keys := make([]string, 0, len(source))
		for key := range source {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		return keys
	}
	keys := slices.Clone(selected)
	slices.Sort(keys)
	return slices.Compact(keys)
}

func collisionSuggestion(key, sourceSpaceID string) string {
	// Derive a short source Space suffix for the collision suggestion.
	short := sourceSpaceID
	if len(short) > 8 {
		short = short[len(short)-8:]
	}

	// Attach the Space suffix to the final object key component.
	idx := strings.LastIndex(key, "/")
	if idx < 0 {
		return key + "~" + short
	}
	return path.Join(key[:idx], key[idx+1:]+"~"+short)
}

func appendIdentityMappings(dst *[]*MigrationIdentityMapping, kind MigrationReferenceKind, values map[string]string) {
	keys := make([]string, 0, len(values))
	for source := range values {
		keys = append(keys, source)
	}
	slices.Sort(keys)
	for _, source := range keys {
		*dst = append(*dst, &MigrationIdentityMapping{Kind: kind, Source: source, Destination: values[source]})
	}
}

func compareIdentityMappings(a, b *MigrationIdentityMapping) int {
	if a.Kind != b.Kind {
		if a.Kind < b.Kind {
			return -1
		}
		return 1
	}
	return strings.Compare(a.Source, b.Source)
}

func compareBlockers(a, b *MigrationBlocker) int {
	if value := strings.Compare(a.Code, b.Code); value != 0 {
		return value
	}
	if value := strings.Compare(a.ObjectType, b.ObjectType); value != 0 {
		return value
	}
	return strings.Compare(strings.Join(a.ObjectKeys, "\x00"), strings.Join(b.ObjectKeys, "\x00"))
}

func compareConflicts(a, b *MigrationConflict) int {
	if value := strings.Compare(a.ObjectKey, b.ObjectKey); value != 0 {
		return value
	}
	if a.Kind < b.Kind {
		return -1
	}
	if a.Kind > b.Kind {
		return 1
	}
	return strings.Compare(a.Detail, b.Detail)
}

func blockerDetail(blocker *MigrationBlocker) string {
	if blocker == nil {
		return "preview is blocked"
	}
	if blocker.ObjectType == "" {
		return blocker.Detail
	}
	return blocker.ObjectType + ": " + blocker.Detail
}

func digestPreview(preview *MigrationPreview) string {
	// Preserve the empty digest for a missing migration preview.
	if preview == nil {
		return ""
	}

	// Prepare a delimiter-separated encoding of the preview fields.
	var b bytes.Buffer
	write := func(values ...string) {
		b.WriteByte(0)
		b.WriteString(strings.Join(values, "\x00"))
	}

	// Encode preview identities and World revisions.
	write(strconv.Itoa(int(preview.Operation)), preview.SourceSpaceId, preview.DestinationSpaceId, strconv.FormatUint(preview.SourceRevision, 10), strconv.FormatUint(preview.DestinationRevision, 10))

	// Encode the planned objects and their immutable roots.
	for _, object := range preview.Objects {
		if object == nil {
			write("object:nil")
			continue
		}
		write("object", object.ObjectKey, object.ObjectType, strconv.FormatUint(object.Revision, 10), object.RootDigest, strconv.FormatUint(object.LogicalBytes, 10))
	}

	// Encode the source and destination identity mappings.
	for _, mapping := range preview.IdentityMappings {
		if mapping == nil {
			write("mapping:nil")
			continue
		}
		write("mapping", strconv.Itoa(int(mapping.Kind)), mapping.Source, mapping.Destination)
	}

	// Encode the migration conflicts and selected resolutions.
	for _, conflict := range preview.Conflicts {
		if conflict == nil {
			write("conflict:nil")
			continue
		}
		write("conflict", strconv.Itoa(int(conflict.Kind)), conflict.ObjectKey, conflict.ObjectType, conflict.SuggestedKey, conflict.Detail, strconv.Itoa(int(conflict.Resolution)), strconv.FormatBool(conflict.ResolutionRequired))
	}

	// Encode the migration blockers and affected objects.
	for _, blocker := range preview.Blockers {
		if blocker == nil {
			write("blocker:nil")
			continue
		}
		write("blocker", blocker.Code, blocker.ObjectType, strings.Join(blocker.ObjectKeys, "\x00"), blocker.Detail)
	}

	// Encode the migration progress counters.
	if preview.GetProgress().SizeVT() == 0 {
		write("progress:nil")
	} else {
		write("progress",
			strconv.FormatUint(preview.Progress.ObjectsSeen, 10),
			strconv.FormatUint(preview.Progress.ObjectsPlanned, 10),
			strconv.FormatUint(preview.Progress.LogicalBytes, 10),
			strconv.FormatUint(preview.Progress.BlocksSeen, 10),
			strconv.FormatUint(preview.Progress.BlocksCopied, 10),
			strconv.FormatUint(preview.Progress.BlocksExisting, 10),
			strconv.FormatUint(preview.Progress.BlocksDeduplicated, 10),
			strconv.FormatUint(preview.Progress.BlocksWritten, 10),
			strconv.FormatUint(preview.Progress.SubtreesSkipped, 10),
			strconv.FormatUint(preview.Progress.DestinationBytesWritten, 10),
			strconv.FormatUint(preview.Progress.NestedSharedObjectsPlanned, 10),
			strconv.FormatUint(preview.Progress.NestedSharedObjectsCompleted, 10),
		)
	}

	// Encode the migration terminal state.
	if preview.GetResult().SizeVT() == 0 {
		write("result:nil")
	} else {
		write("result", strconv.Itoa(int(preview.Result.State)), preview.Result.Code, preview.Result.Detail)
	}

	// Encode capacity preflight and hash the complete preview.
	write("capacity", strconv.FormatUint(preview.DestinationCapacity, 10), strconv.FormatBool(preview.CapacityKnown))
	hash := sha256.Sum256(b.Bytes())
	return hex.EncodeToString(hash[:])
}

func supportedOperation(operation MigrationOperation) bool {
	switch operation {
	case MigrationOperation_MIGRATION_OPERATION_COPY,
		MigrationOperation_MIGRATION_OPERATION_MERGE,
		MigrationOperation_MIGRATION_OPERATION_COPY_OBJECTS,
		MigrationOperation_MIGRATION_OPERATION_MOVE_OBJECTS,
		MigrationOperation_MIGRATION_OPERATION_SPLIT:
		return true
	default:
		return false
	}
}

func normalizeOperation(operation MigrationOperation) MigrationOperation {
	if operation == MigrationOperation_MIGRATION_OPERATION_UNSPECIFIED {
		return MigrationOperation_MIGRATION_OPERATION_COPY
	}
	return operation
}
