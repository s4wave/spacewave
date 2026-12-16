package forge_world

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	identity_world "github.com/s4wave/spacewave/identity/world"
)

// KeypairObjects keeps the Forge objects linked to a set of keypairs, and
// updates the list from the World changes since its last update instead of
// listing every linked object again, which costs the linked objects and grows
// with every Task, Pass and Execution.
//
// The zero value is ready to use. A KeypairObjects is not safe for concurrent
// use: the loop that watches the World owns it.
type KeypairObjects struct {
	// valid is set when keypairKeys and objKeys describe the World at the
	// last successful Update.
	valid bool
	// keypairKeys are the sorted, distinct keypair keys objKeys was listed for.
	keypairKeys []string
	// objKeys are the sorted object keys ListKeypairObjects lists for
	// keypairKeys. The slice is never modified once Update returned it.
	objKeys []string
}

// Reset drops the kept list, so the next Update lists every linked object.
func (k *KeypairObjects) Reset() {
	k.valid, k.keypairKeys, k.objKeys = false, nil, nil
}

// Update returns the sorted keys of the Forge objects linked to keypairKeys in
// w, the list ListKeypairObjects returns. The caller must not modify it.
//
// changes are the World changes since the previous Update, from the World state
// that Update read, or nil when unknown. The list is read in full on the first
// Update, after Reset, when changes is nil or Unknown, and when keypairKeys
// differ from the previous Update's. Otherwise only the objects the changes
// name are read again: each changed link to a keypair, and each changed type
// edge to a Forge type. A change that came before the previous Update's reads
// is harmless, since each object is read from w as it is now.
//
// Reads through w record, for a read set that watches them, the links to each
// keypair and the type edges to each Forge type, and the links and types of the
// objects named by changes. A later change to the list makes one of them
// change, so the caller runs Update again with the changes since.
//
// An error resets the kept list.
func (k *KeypairObjects) Update(
	ctx context.Context,
	w world.WorldState,
	keypairKeys []string,
	changes *world.ChangeSet,
) ([]string, error) {
	// Compare against the keypairs of the previous Update in a canonical order.
	keypairKeys = slices.Clone(keypairKeys)
	slices.Sort(keypairKeys)
	keypairKeys = slices.Compact(keypairKeys)
	incremental := k.valid && changes != nil && !changes.Unknown && slices.Equal(k.keypairKeys, keypairKeys)

	// List every linked object, or patch the kept list with the changes.
	var objKeys []string
	var err error
	if incremental {
		objKeys, err = k.patch(ctx, w, changes)
	} else {
		objKeys, err = ListKeypairObjects(ctx, w, keypairKeys...)
		if err == nil {
			slices.Sort(objKeys)
			objKeys = slices.Compact(objKeys)
		}
	}
	if err != nil {
		k.Reset()
		return nil, err
	}

	// Keep the list for the next Update.
	k.valid, k.keypairKeys, k.objKeys = true, keypairKeys, objKeys
	return objKeys, nil
}

// patch returns the kept list with each object the changes name read again in w.
func (k *KeypairObjects) patch(ctx context.Context, w world.WorldState, changes *world.ChangeSet) ([]string, error) {
	// With no keypair, no object is linked to one.
	if len(k.keypairKeys) == 0 {
		return k.objKeys, nil
	}

	// Record the reads that wake the caller for a link to a keypair or a type
	// edge to a Forge type, which no object the changes name stands for yet.
	edgePred := identity_world.PredObjectToKeypair.String()
	typePred := world_types.TypePred.String()
	linkObjs := make(map[string]struct{}, len(k.keypairKeys))
	for _, keypairKey := range k.keypairKeys {
		filter := world.NewGraphQuadWithKeys("", edgePred, keypairKey, "")
		if _, err := w.LookupGraphQuads(ctx, filter, 1); err != nil {
			return nil, err
		}
		linkObjs[filter.GetObj()] = struct{}{}
	}
	typeObjs := make(map[string]struct{}, len(ForgeObjectTypeIDs))
	for _, typeID := range ForgeObjectTypeIDs {
		filter := world.NewGraphQuadWithKeys("", typePred, world_types.BuildTypeObjectKey(typeID), "")
		if _, err := w.LookupGraphQuads(ctx, filter, 1); err != nil {
			return nil, err
		}
		typeObjs[filter.GetObj()] = struct{}{}
	}

	// Collect the objects whose link to a keypair or Forge type changed. A
	// deleted object's links and types are quads too, and a changed key alone
	// moves neither.
	var changed []string
	for _, q := range changes.Quads {
		var named map[string]struct{}
		switch q.GetPredicate() {
		case edgePred:
			named = linkObjs
		case typePred:
			named = typeObjs
		default:
			continue
		}
		if _, ok := named[q.GetObj()]; !ok {
			continue
		}
		key, err := world.GraphValueToKey(q.GetSubject())
		if err != nil {
			return nil, errors.Wrap(err, "changed quad subject")
		}
		changed = append(changed, key)
	}
	if len(changed) == 0 {
		return k.objKeys, nil
	}
	slices.Sort(changed)
	changed = slices.Compact(changed)

	// Read each changed object's links, then the type of each linked one.
	linked, err := k.linkedObjects(ctx, w, changed)
	if err != nil {
		return nil, err
	}
	metadata, err := world_types.GetObjectMetadataBatch(ctx, w, linked)
	if err != nil {
		return nil, err
	}
	forge := make(map[string]struct{}, len(metadata))
	for _, md := range metadata {
		if slices.Contains(ForgeObjectTypeIDs, md.TypeID) {
			forge[md.ObjectKey] = struct{}{}
		}
	}

	// Insert the changed objects that are linked Forge objects, and remove the
	// others, on a copy of the kept list.
	objKeys := slices.Clone(k.objKeys)
	for _, key := range changed {
		pos, listed := slices.BinarySearch(objKeys, key)
		_, want := forge[key]
		switch {
		case want && !listed:
			objKeys = slices.Insert(objKeys, pos, key)
		case !want && listed:
			objKeys = slices.Delete(objKeys, pos, pos+1)
		}
	}
	return objKeys, nil
}

// linkedObjects returns the sorted keys among objKeys that have a link to any of
// the keypairs, with one batch of exact lookups.
func (k *KeypairObjects) linkedObjects(ctx context.Context, w world.WorldState, objKeys []string) ([]string, error) {
	// Look up each object's link to each keypair.
	edgePred := identity_world.PredObjectToKeypair.String()
	filters := make([]world.GraphQuad, 0, len(objKeys)*len(k.keypairKeys))
	for _, objKey := range objKeys {
		for _, keypairKey := range k.keypairKeys {
			filters = append(filters, world.NewGraphQuadWithKeys(objKey, edgePred, keypairKey, ""))
		}
	}
	found, err := w.LookupGraphQuadsBatch(ctx, filters, 1)
	if err != nil {
		return nil, err
	}
	if len(found) != len(filters) {
		return nil, errors.Errorf("link lookup returned %d results for %d filters", len(found), len(filters))
	}

	// Keep the objects with a link to at least one keypair.
	linked := make([]string, 0, len(objKeys))
	for i, objKey := range objKeys {
		for j := range k.keypairKeys {
			if len(found[i*len(k.keypairKeys)+j]) != 0 {
				linked = append(linked, objKey)
				break
			}
		}
	}
	return linked, nil
}
