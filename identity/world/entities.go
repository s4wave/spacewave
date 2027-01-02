package identity_world

import (
	"context"
	"slices"
	"strings"

	"github.com/aperturerobotics/cayley/quad"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/identity"
)

const (
	// EntityPrefix is the prefix applied to domain-id/entity-id.
	EntityPrefix = "e/"
	// EntityTypeID is the type identifier for a Entity.
	EntityTypeID = "identity/entity"

	// PredEntityToDomainInfo is the predicate linking Entity to a DomainInfo.
	PredEntityToDomainInfo = quad.IRI("identity/entity-domain")
)

// NewEntityKey builds a key from a session id.
func NewEntityKey(domainID, entityID string) string {
	return strings.Join([]string{
		EntityPrefix,
		domainID, "/",
		entityID,
	}, "")
}

// NewEntityToDomainInfoQuad creates a quad linking an entity to a domain info.
func NewEntityToDomainInfoQuad(entityObjKey, domainInfoObjKey string) world.GraphQuad {
	return world.NewGraphQuadWithKeys(
		entityObjKey,
		PredEntityToDomainInfo.String(),
		domainInfoObjKey,
		"",
	)
}

// FollowEntity follows & checks a reference to a Entity.
func FollowEntity(
	ctx context.Context,
	accessState world.AccessWorldStateFunc,
	entityRef *bucket.ObjectRef,
) (*identity.Entity, error) {
	entity, _, err := followEntityWithKeypairs(ctx, accessState, entityRef)
	return entity, err
}

// followEntityWithKeypairs follows, validates, and verifies an Entity reference
// once, returning both the entity and its verified keypairs so callers do not
// re-verify signatures.
func followEntityWithKeypairs(
	ctx context.Context,
	accessState world.AccessWorldStateFunc,
	entityRef *bucket.ObjectRef,
) (*identity.Entity, []*identity.EntityKeypair, error) {
	// Validate the entity reference before reading its block.
	if entityRef.GetEmpty() {
		return nil, nil, world.NewOpRefusedError(errors.New("empty entity ref"))
	}
	if err := entityRef.Validate(); err != nil {
		return nil, nil, world.NewOpRefusedError(err)
	}

	// Decode the referenced entity block, refusing malformed records.
	var entity *identity.Entity
	_, err := world.AccessObject(ctx, accessState, entityRef, func(bcs *block.Cursor) error {
		var err error
		entity, err = identity.UnmarshalEntity(ctx, bcs)
		return err
	})
	if err != nil {
		return nil, nil, world.RefuseDecodeError(err)
	}

	// Validate IDs and verify each keypair signature once.
	if err := entity.ValidateIDs(); err != nil {
		return nil, nil, world.NewOpRefusedError(err)
	}
	keypairs, err := entity.UnmarshalVerifyKeypairs()
	if err != nil {
		return nil, nil, world.NewOpRefusedError(err)
	}
	return entity, keypairs, nil
}

// LookupEntity looks up an entity with the given key.
// returns nil, nil, nil if not found.
func LookupEntity(ctx context.Context, w world.WorldState, objKey string) (*identity.Entity, world.ObjectState, error) {
	// Look up the entity object and preserve its handle for the caller.
	obj, objFound, err := w.GetObject(ctx, objKey)
	if err != nil {
		world.ReleaseObjectState(obj)
		return nil, nil, err
	}
	if !objFound {
		return nil, nil, nil
	}

	// Decode the stored entity while preserving its object handle.
	var entity *identity.Entity
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var err error
		entity, err = identity.UnmarshalEntity(ctx, bcs)
		return err
	})
	if err != nil {
		world.ReleaseObjectState(obj)
		return nil, nil, err
	}
	return entity, obj, nil
}

// LookupEntities looks up a list of entities by object key.
func LookupEntities(ctx context.Context, w world.WorldState, objKeys []string) ([]*identity.Entity, error) {
	ents := make([]*identity.Entity, len(objKeys))
	var err error
	for i, objKey := range objKeys {
		var state world.ObjectState
		ents[i], state, err = LookupEntity(ctx, w, objKey)
		world.ReleaseObjectState(state)
		if err != nil {
			return nil, err
		}
	}

	return ents, nil
}

// CollectAllEntities collects all Entity states located in the store.
// returns list of entities and object keys.
func CollectAllEntities(ctx context.Context, w world.WorldState) ([]*identity.Entity, []string, error) {
	// Collect and sort the object keys for stored entities.
	var objKeys []string
	err := world_types.IterateObjectsWithType(ctx, w, EntityTypeID, func(objKey string) (bool, error) {
		if !strings.HasPrefix(objKey, EntityPrefix) {
			return true, nil
		}
		objKeys = append(objKeys, objKey)
		return true, nil
	})
	if err != nil {
		return nil, nil, err
	}
	slices.Sort(objKeys)

	// Resolve the collected entity keys.
	entityList, err := LookupEntities(ctx, w, objKeys)
	return entityList, objKeys, err
}

// ListEntityKeypairs lists all Keypair linked to by the given entities.
// returns list of object keys.
func ListEntityKeypairs(ctx context.Context, w world.WorldState, entityKeys ...string) ([]string, error) {
	return ListObjectKeypairs(ctx, w, entityKeys...)
}

// CollectEntityKeypairs collects all Keypair linked to by the given entities.
// returns list of Keypair for each object key.
func CollectEntityKeypairs(ctx context.Context, w world.WorldState, entityKeys ...string) ([]*identity.Keypair, []string, error) {
	return CollectObjectKeypairs(ctx, w, entityKeys...)
}
