package space_backup_restore

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	"github.com/s4wave/spacewave/db/block/refscan"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/hash"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	"github.com/sirupsen/logrus"
)

// defaultRehydrateBatchSize bounds objects committed per World transaction.
const defaultRehydrateBatchSize = 64

// errUndeclaredChildren is a block of a typed object that a re-encryption would
// break: one that may hold children no type declares, or that carries the
// transform of its child.
var errUndeclaredChildren = errors.New("block may hold children its type does not declare")

// rehydrateObject describes one non-Secret World object queued for import.
type rehydrateObject struct {
	// key is the World object key.
	key string
	// rootRef is the object root reference in the mounted snapshot World.
	rootRef *bucket.ObjectRef
	// typeID is the World type ID of the object, if any.
	typeID string
}

// RehydrateSpace creates a fresh writable Space (or uses opts.TargetEngine) on
// a blank state root, re-encrypts and imports all non-Secret World objects and
// graph quads under the fresh Space's own block transform, and re-creates each
// sealed Secret in a brand-new nested SharedObject owned by the new Space so
// writes and backups can resume cleanly.
func RehydrateSpace(
	ctx context.Context,
	mounted *MountedBackup,
	opts RehydrateOptions,
) (*RehydrateResult, error) {
	// Validate inputs before creating a Space or mutating storage.
	if mounted == nil || mounted.Engine() == nil {
		return nil, errors.New("mounted backup is required")
	}
	var secrets []*space_backup.SecretBackupEntry
	if !opts.SkipSecrets {
		secrets = mounted.Snapshot().GetSecrets()
	}
	if len(secrets) > 0 && opts.CreateSecret == nil && (opts.Bus == nil || opts.SharedObjectProvider == nil) {
		return nil, errors.New("bus and shared object provider are required to rehydrate secrets")
	}
	if opts.TargetEngine != nil && len(secrets) > 0 && opts.CreateSecret == nil && opts.TargetSpaceID == "" {
		return nil, errors.New("target space id is required when rehydrating secrets into an existing engine")
	}

	// Create and mount a fresh writable Space unless TargetEngine was supplied.
	targetEngine := opts.TargetEngine
	targetSpaceID := opts.TargetSpaceID
	var createdRef *sobject.SharedObjectRef
	if targetEngine == nil {
		if opts.Bus == nil || opts.SharedObjectProvider == nil {
			return nil, errors.New("bus and shared object provider are required to create a fresh space")
		}
		soMeta, err := space.NewSharedObjectMeta(opts.SpaceName)
		if err != nil {
			return nil, err
		}
		targetSpaceID = ulid.NewULID()
		createdRef, err = opts.SharedObjectProvider.CreateSharedObject(ctx, targetSpaceID, soMeta, opts.OwnerType, opts.OwnerID)
		if err != nil {
			return nil, errors.Wrap(err, "create fresh space shared object")
		}
		mountedSpace, mountRef, err := space.ExMountSpaceSoBody(ctx, opts.Bus, createdRef, false, nil)
		if err != nil {
			return nil, errors.Wrap(err, "mount fresh space")
		}
		defer mountRef.Release()
		targetEngine = mountedSpace.GetSharedObjectBody().GetWorldEngine()
	}

	// Resolve block constructors and batching defaults.
	rootTypes := opts.RootTypes
	if rootTypes == nil {
		rootTypes = optypes.BlockConstructors(ctx)
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = defaultRehydrateBatchSize
	}

	// Open one read transaction on the mounted snapshot World.
	srcTx, err := mounted.Engine().NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer srcTx.Discard()

	// Build object-key-to-type lookup once from ListTypeCounts and ListObjectsWithType.
	objTypes, secretKeys, err := indexWorldObjectTypes(ctx, srcTx, rootTypes)
	if err != nil {
		return nil, err
	}
	restoredSecretSet := make(map[string]struct{}, len(secrets))
	for _, entry := range secrets {
		restoredSecretSet[entry.GetObjectKey()] = struct{}{}
	}
	skippedSecretKeys := make(map[string]struct{})
	for key := range secretKeys {
		if _, restored := restoredSecretSet[key]; !restored {
			skippedSecretKeys[key] = struct{}{}
		}
	}

	// Collect all non-Secret objects from the source World.
	objects, err := collectRehydrateObjects(ctx, srcTx, objTypes, secretKeys)
	if err != nil {
		return nil, err
	}

	// Re-encrypt and import non-Secret objects in bounded batches held by a destination stage.
	result := &RehydrateResult{
		SpaceRef:        createdRef.CloneVT(),
		SpaceID:         targetSpaceID,
		SecretsRestored: make([]string, 0, len(secrets)),
		SkippedSecrets:  mounted.SkippedSecrets(),
	}
	memo := newReencryptMemo()
	verbatim := newVerbatimCopy(mounted.le)
	for start := 0; start < len(objects); start += batchSize {
		end := min(start+batchSize, len(objects))
		if err := copyObjectBatch(ctx, mounted.PackStore(), srcTx, targetEngine, objects[start:end], rootTypes, memo, verbatim); err != nil {
			return nil, err
		}
		result.ObjectsCopied += end - start
	}
	result.BlocksCopied = len(memo.refs) + len(verbatim.seen)
	result.UnresolvedRefs = slices.Sorted(maps.Keys(verbatim.unresolved))

	// Re-create each sealed Secret in a brand-new nested SharedObject owned by the fresh Space.
	for _, entry := range secrets {
		if opts.CreateSecret != nil {
			if err := opts.CreateSecret(ctx, entry); err != nil {
				return nil, errors.Wrapf(err, "recreate secret %s", entry.GetObjectKey())
			}
			result.SecretsRestored = append(result.SecretsRestored, entry.GetObjectKey())
			continue
		}
		payload := entry.GetPayload()
		ts := time.Now()
		if updatedAt := payload.GetUpdatedAt(); updatedAt != nil && !updatedAt.AsTime().IsZero() {
			ts = updatedAt.AsTime()
		}
		_, err := s4wave_secret.CreateSecret(ctx, opts.Bus, opts.SharedObjectProvider, targetEngine, s4wave_secret.CreateSecretOptions{
			ObjectKey:   entry.GetObjectKey(),
			SpaceID:     targetSpaceID,
			DisplayName: entry.GetDisplayName(),
			Kind:        entry.GetKind(),
			ContentType: payload.GetContentType(),
			Value:       payload.GetValue(),
			Timestamp:   ts,
		})
		if err != nil {
			return nil, errors.Wrapf(err, "recreate secret %s", entry.GetObjectKey())
		}
		result.SecretsRestored = append(result.SecretsRestored, entry.GetObjectKey())
	}

	// Collect World graph quads, dropping any quad referencing a skipped secret
	// in Subject, Object, or Label position, and skipping duplicate type quads
	// already written by CreateSecret.
	var quads []world.GraphQuad
	secretTypeObj := world.KeyToGraphValue(world_types.BuildTypeObjectKey(s4wave_secret.SecretTypeID)).String()
	typePred := world_types.TypePred.String()
	if err := srcTx.IterateGraphQuads(ctx, nil, func(q world.GraphQuad) error {
		if quadReferencesAnyKey(q, skippedSecretKeys) {
			return nil
		}
		if subjKey, err := world.GraphValueToKey(q.GetSubject()); err == nil {
			if _, restored := restoredSecretSet[subjKey]; restored {
				if q.GetPredicate() == typePred && q.GetObj() == secretTypeObj {
					return nil
				}
			}
		}
		quads = append(quads, q)
		return nil
	}); err != nil {
		return nil, errors.Wrap(err, "iterate source graph quads")
	}

	// Commit collected graph quads in bounded write transactions.
	quadBatch := batchSize * 4
	for start := 0; start < len(quads); start += quadBatch {
		end := min(start+quadBatch, len(quads))
		wtx, err := targetEngine.NewTransaction(ctx, true)
		if err != nil {
			return nil, errors.Wrap(err, "open target quad transaction")
		}
		for _, q := range quads[start:end] {
			if err := wtx.SetGraphQuad(ctx, q); err != nil {
				wtx.Discard()
				return nil, errors.Wrap(err, "copy graph quad")
			}
		}
		if err := wtx.Commit(ctx); err != nil {
			wtx.Discard()
			return nil, errors.Wrap(err, "commit target graph quads")
		}
		result.QuadsCopied += end - start
	}

	// Fence all rehydrated writes durable before returning.
	if _, err := targetEngine.Sync(ctx); err != nil {
		return nil, errors.Wrap(err, "sync rehydrated space")
	}
	return result, nil
}

// quadReferencesAnyKey reports whether q's Subject, Object, or Label decodes
// to any object key in keys.
func quadReferencesAnyKey(q world.GraphQuad, keys map[string]struct{}) bool {
	if len(keys) == 0 {
		return false
	}
	for _, field := range []string{q.GetSubject(), q.GetObj(), q.GetLabel()} {
		if field == "" {
			continue
		}
		if key, err := world.GraphValueToKey(field); err == nil {
			if _, ok := keys[key]; ok {
				return true
			}
		}
	}
	return false
}

// collectRehydrateObjects reads every non-Secret object key and root reference
// from srcTx, releasing each acquired ObjectState on every path.
func collectRehydrateObjects(
	ctx context.Context,
	srcTx world.WorldState,
	objTypes map[string]string,
	secretKeys map[string]struct{},
) ([]rehydrateObject, error) {
	// List all non-Secret object keys from the World index.
	var keys []string
	iter := srcTx.IterateObjects(ctx, "", false)
	for iter.Next() {
		key := iter.Key()
		if _, isSecret := secretKeys[key]; isSecret {
			continue
		}
		keys = append(keys, key)
	}
	if err := iter.Err(); err != nil {
		iter.Close()
		return nil, errors.Wrap(err, "iterate source objects")
	}
	iter.Close()

	// Resolve each key's root reference while releasing its ObjectState.
	objects := make([]rehydrateObject, 0, len(keys))
	for _, key := range keys {
		rootRef, found, err := readObjectRootRef(ctx, srcTx, key)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		objects = append(objects, rehydrateObject{
			key:     key,
			rootRef: rootRef,
			typeID:  objTypes[key],
		})
	}
	return objects, nil
}

// readObjectRootRef looks up key in ws, clones its root ref, and always
// releases the acquired ObjectState.
func readObjectRootRef(ctx context.Context, ws world.WorldState, key string) (*bucket.ObjectRef, bool, error) {
	// Acquire the object state and ensure it releases on all return paths.
	objState, found, err := ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return nil, false, errors.Wrapf(err, "read source object %s", key)
	}
	if !found {
		return nil, false, nil
	}
	rootRef, _, err := objState.GetRootRef(ctx)
	if err != nil {
		return nil, false, errors.Wrapf(err, "read source root ref %s", key)
	}
	return rootRef.CloneVT(), true, nil
}

// indexWorldObjectTypes maps each typed object key in ws to its primary type
// ID, never allowing a marker type without a registered block constructor to
// overwrite a constructor-bearing type ID, and returns the set of
// spacewave/secret object keys.
func indexWorldObjectTypes(
	ctx context.Context,
	ws world.WorldState,
	rootTypes packcopy_world.RootTypes,
) (map[string]string, map[string]struct{}, error) {
	// Read type counts from the World root alone and sort deterministically.
	counts, err := ws.ListTypeCounts(ctx)
	if err != nil {
		return nil, nil, errors.Wrap(err, "list source type counts")
	}
	sortedCounts := slices.Clone(counts)
	slices.SortFunc(sortedCounts, func(a, b *world.TypeCount) int {
		return cmp.Compare(a.GetTypeId(), b.GetTypeId())
	})

	// List each present type, preserving constructor-bearing types over markers.
	objTypes := make(map[string]string)
	secretKeys := make(map[string]struct{})
	for _, tc := range sortedCounts {
		if tc.GetCount() == 0 {
			continue
		}
		typeID := tc.GetTypeId()
		hasCtor := resolveBlockCtor(ctx, rootTypes, typeID) != nil
		keys, err := world_types.ListObjectsWithType(ctx, ws, typeID)
		if err != nil {
			return nil, nil, errors.Wrapf(err, "list objects of type %s", typeID)
		}
		for _, key := range keys {
			if typeID == s4wave_secret.SecretTypeID {
				secretKeys[key] = struct{}{}
			}
			if prev, exists := objTypes[key]; exists {
				if resolveBlockCtor(ctx, rootTypes, prev) != nil && !hasCtor {
					continue
				}
			}
			objTypes[key] = typeID
		}
	}
	return objTypes, secretKeys, nil
}

// copyObjectBatch re-encrypts one batch of objects from srcTx under
// targetEngine's own block transform and commits them in one write transaction.
func copyObjectBatch(
	ctx context.Context,
	srcPack *block_store_s3.PackStore,
	srcTx world.WorldState,
	targetEngine world.Engine,
	batch []rehydrateObject,
	rootTypes packcopy_world.RootTypes,
	memo *reencryptMemo,
	verbatim *verbatimCopy,
) error {
	// Stage copied blocks so the collector keeps them live until commit.
	stage, err := targetEngine.StageWorldState(ctx)
	if err != nil {
		return errors.Wrap(err, "stage target space")
	}
	defer stage.Release()
	dstCursor, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		return errors.Wrap(err, "build target storage cursor")
	}
	defer dstCursor.Release()

	// Re-encrypt each non-empty object DAG under the destination Space's transform.
	dstStore := dstCursor.GetBlockStore()
	dstXfrm := dstCursor.GetTransformer()
	dstBucketID := dstCursor.GetOpArgs().GetBucketId()
	dstHashType := dstStore.GetHashType()
	if dstHashType == hash.HashType_HashType_UNKNOWN {
		dstHashType = hash.HashType_HashType_SHA256
	}
	type stagedObject struct {
		key string
		ref *bucket.ObjectRef
	}
	staged := make([]stagedObject, len(batch))
	for i, item := range batch {
		if item.rootRef.GetRootRef().GetEmpty() {
			staged[i] = stagedObject{key: item.key}
			continue
		}
		ctor := resolveBlockCtor(ctx, rootTypes, item.typeID)
		var objRef *bucket.ObjectRef
		err := srcTx.AccessWorldState(ctx, item.rootRef, func(srcCursor *bucket_lookup.Cursor) error {
			// Copy an object verbatim, with the transform that reads it.
			copyVerbatim := func() error {
				if err := copyUntypedBlockClosure(ctx, srcPack, srcCursor.GetTransformer(), dstStore, srcCursor.GetRef().GetRootRef(), verbatim); err != nil {
					return err
				}
				objRef = srcCursor.RefWithInlineTransform(srcCursor.GetRef())
				objRef.BucketId = dstBucketID
				return nil
			}
			if ctor == nil {
				return copyVerbatim()
			}

			// Re-encrypt typed objects under the fresh Space's own block transform.
			// Copy one verbatim when a block in it has children no type declares,
			// whose refs a re-encryption cannot rewrite.
			newRoot, reencErr := reencryptBlockDAG(
				ctx,
				srcCursor.GetBlockStore(),
				srcCursor.GetTransformer(),
				dstStore,
				dstXfrm,
				dstHashType,
				srcCursor.GetRef().GetRootRef(),
				ctor,
				nil,
				memo,
			)
			if errors.Is(reencErr, errUndeclaredChildren) {
				memo.giveUp()
				return copyVerbatim()
			}
			if reencErr != nil {
				return reencErr
			}
			memo.keep()
			objRef = &bucket.ObjectRef{BucketId: dstBucketID, RootRef: newRoot}
			return nil
		})
		if err != nil {
			return errors.Wrapf(err, "reencrypt object %s", item.key)
		}
		staged[i] = stagedObject{key: item.key, ref: objRef}
	}

	// Commit the batch into the target World before releasing the stage.
	wtx, err := targetEngine.NewTransaction(ctx, true)
	if err != nil {
		return errors.Wrap(err, "open target write transaction")
	}
	for _, item := range staged {
		if err := upsertTargetObject(ctx, wtx, item.key, item.ref); err != nil {
			wtx.Discard()
			return err
		}
	}
	if err := wtx.Commit(ctx); err != nil {
		wtx.Discard()
		return errors.Wrap(err, "commit target objects")
	}
	return nil
}

// upsertTargetObject creates or updates key in wtx while ensuring every
// acquired ObjectState is released on all paths.
func upsertTargetObject(ctx context.Context, wtx world.WorldState, key string, ref *bucket.ObjectRef) error {
	// Look up any existing object and release it before returning.
	existing, found, err := wtx.GetObject(ctx, key)
	defer world.ReleaseObjectState(existing)
	if err != nil {
		return errors.Wrapf(err, "lookup target object %s", key)
	}
	if !found {
		obj, err := wtx.CreateObject(ctx, key, ref)
		world.ReleaseObjectState(obj)
		if err != nil {
			return errors.Wrapf(err, "create target object %s", key)
		}
		return nil
	}
	if ref != nil && !ref.GetRootRef().GetEmpty() {
		if _, err := existing.SetRootRef(ctx, ref, nil); err != nil {
			return errors.Wrapf(err, "update target object %s", key)
		}
	}
	return nil
}

// reencryptBlockDAG decodes srcRef through srcXfrm, recursively re-encrypts
// all child blocks into dstStore under dstXfrm with exact walk Refs and
// HeldRefs separated, and returns the new destination BlockRef. It returns
// errUndeclaredChildren for a block that may hold children its type does not
// declare, which it would lose.
func reencryptBlockDAG(
	ctx context.Context,
	srcStore block.StoreOps,
	srcXfrm block.Transformer,
	dstStore block.StoreOps,
	dstXfrm block.Transformer,
	dstHashType hash.HashType,
	srcRef *block.BlockRef,
	ctor block.Ctor,
	treeValues block.Ctor,
	memo *reencryptMemo,
) (*block.BlockRef, error) {
	// Empty refs remain empty without touching storage.
	if srcRef.GetEmpty() {
		return nil, nil
	}
	refKey := srcRef.Key()
	if cached, ok := memo.refs[refKey]; ok {
		return cached.Clone(), nil
	}

	// Fetch, verify, and decode the source block under the backup's transform.
	stored, err := srcStore.GetStoredBlock(ctx, srcRef)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, errors.Wrap(block.ErrNotFound, srcRef.MarshalString())
	}
	raw := stored.Data
	if err := srcRef.VerifyData(raw, false); err != nil {
		return nil, errors.Wrapf(err, "verify source block %s", srcRef.MarshalString())
	}
	plain := raw
	if srcXfrm != nil {
		plain, err = srcXfrm.DecodeBlock(raw)
		if err != nil && ctor == nil {
			// A block that no type claims may be under a transform of its own.
			return nil, errors.Wrap(errUndeclaredChildren, srcRef.MarshalString())
		}
		if err != nil {
			return nil, errors.Wrapf(err, "decode source block %s", srcRef.MarshalString())
		}
	}

	// Recursively re-encrypt child refs when a typed block constructor is known,
	// keeping walk edges and held-only edges strictly disjoint.
	outPlain := plain
	var outRefs []*block.BlockRef
	var outHeldRefs []*block.BlockRef
	if ctor == nil {
		// Without a type, only a block without children is safe to rewrite.
		if mayHaveChildren(stored, plain) {
			return nil, errors.Wrap(errUndeclaredChildren, srcRef.MarshalString())
		}
	} else {
		blk := ctor()
		if err := blk.UnmarshalVT(plain); err != nil {
			return nil, errors.Wrapf(err, "unmarshal source block %s", srcRef.MarshalString())
		}
		edges, err := block.ExtractEdges(blk)
		if err != nil {
			return nil, errors.Wrapf(err, "extract edges %s", srcRef.MarshalString())
		}
		if kids, ok := refscan.ReadUndeclared(blk, edges, plain); ok && len(kids.Refs) != 0 {
			return nil, errors.Wrap(errUndeclaredChildren, srcRef.MarshalString())
		}
		changed, err := reencryptNodeRefs(ctx, srcStore, srcXfrm, dstStore, dstXfrm, dstHashType, blk, treeValues, memo)
		if err != nil {
			return nil, err
		}
		edges, err = block.ExtractEdges(blk)
		if err != nil {
			return nil, errors.Wrapf(err, "extract edges %s", srcRef.MarshalString())
		}
		outRefs = block.IdentityRefs(edges.Walk)
		outHeldRefs = block.IdentityRefs(edges.Held)
		if changed {
			outPlain, err = blk.MarshalVT()
			if err != nil {
				return nil, errors.Wrapf(err, "marshal reencrypted block %s", srcRef.MarshalString())
			}
		}
	}

	// Encode the block under the fresh Space's transform and compute its ref.
	encoded := outPlain
	if dstXfrm != nil {
		encoded, err = dstXfrm.EncodeBlock(outPlain)
		if err != nil {
			return nil, errors.Wrapf(err, "encode target block %s", srcRef.MarshalString())
		}
	}
	putOpts := &block.PutOpts{
		HashType:  dstHashType,
		Refs:      outRefs,
		HeldRefs:  outHeldRefs,
		RefsKnown: true,
	}
	newRef, err := block.BuildBlockRef(encoded, putOpts)
	if err != nil {
		return nil, err
	}

	// Store the re-encrypted block with exact known refs and memoize its ref.
	putOpts.ForceBlockRef = newRef
	if _, _, err := dstStore.PutBlock(ctx, encoded, putOpts); err != nil {
		return nil, errors.Wrapf(err, "put target block %s", newRef.MarshalString())
	}
	memo.add(refKey, newRef.Clone())
	return newRef, nil
}

// mayHaveChildren reports whether a block without a known type may have children:
// its bytes or its recorded list name one, or no list was recorded. plain is its
// decoded bytes.
func mayHaveChildren(stored *block.StoredBlock, plain []byte) bool {
	if !stored.RefsSource.Recorded() {
		return true
	}
	listed := stored.Refs
	if kids, ok := refscan.ReadChildren(nil, plain); ok {
		listed = kids.Correct(listed)
	}
	return len(listed) != 0
}

// reencryptNodeRefs rewrites all outgoing BlockRefs inside node and its inline
// sub-blocks by recursively re-encrypting each referenced child block.
func reencryptNodeRefs(
	ctx context.Context,
	srcStore block.StoreOps,
	srcXfrm block.Transformer,
	dstStore block.StoreOps,
	dstXfrm block.Transformer,
	dstHashType hash.HashType,
	node any,
	treeValues block.Ctor,
	memo *reencryptMemo,
) (bool, error) {
	// A ref that carries the transform of its root cannot name a block under the
	// fresh Space's transform. A root in another bucket is held and not rewritten.
	if head, ok := node.(*bucket.ObjectRef); ok && head.HasTransformTable() && head.GetBucketId() == "" && !head.GetRootRef().GetEmpty() {
		return false, errors.Wrap(errUndeclaredChildren, head.GetRootRef().MarshalString())
	}

	// Rewrite direct BlockWithRefs entries in deterministic field ID order.
	var changed bool
	if withRefs, ok := node.(block.BlockWithRefs); ok {
		refs, err := withRefs.GetBlockRefs()
		if err != nil {
			return false, err
		}
		treeNode, isTreeNode := node.(kvtx_block.TreeNode)
		for _, id := range slices.Sorted(maps.Keys(refs)) {
			childRef := refs[id]
			if childRef.GetEmpty() {
				continue
			}
			childCtor := withRefs.GetBlockRefCtor(id)
			childTreeValues := treeValues
			if childCtor == nil {
				childCtor = kvtx_block.TreeValueCtor(node, id, treeValues)
			}
			if isTreeNode {
				if isVal, _ := treeNode.TreeValueRef(id); isVal {
					childTreeValues = nil
				}
			}
			newChildRef, err := reencryptBlockDAG(ctx, srcStore, srcXfrm, dstStore, dstXfrm, dstHashType, childRef, childCtor, childTreeValues, memo)
			if err != nil {
				return false, err
			}
			if err := withRefs.ApplyBlockRef(id, newChildRef); err != nil {
				return false, err
			}
			changed = true
		}
	}

	// Recurse into inline sub-blocks, updating tree value constructors via TreeOwner.
	if withSubs, ok := node.(block.BlockWithSubBlocks); ok {
		subs := withSubs.GetSubBlocks()
		for _, id := range slices.Sorted(maps.Keys(subs)) {
			sub := subs[id]
			if sub == nil || sub.IsNil() {
				continue
			}
			subValues := kvtx_block.SubTreeValues(node, id, treeValues)
			subChanged, err := reencryptNodeRefs(ctx, srcStore, srcXfrm, dstStore, dstXfrm, dstHashType, sub, subValues, memo)
			if err != nil {
				return false, err
			}
			if subChanged {
				changed = true
			}
		}
	}
	return changed, nil
}

// verbatimCopy is the state of the verbatim copies of one restore.
type verbatimCopy struct {
	// seen holds the blocks copied.
	seen map[block.RefKey]struct{}
	// unresolved holds the refs that only a block's bytes name and the packs
	// lack.
	unresolved map[string]struct{}
	// xfrms finds the transform of each child.
	xfrms *packcopy_world.ScanTransforms
}

// newVerbatimCopy returns the state of a restore that has copied nothing.
func newVerbatimCopy(le *logrus.Entry) *verbatimCopy {
	return &verbatimCopy{
		seen:       make(map[block.RefKey]struct{}),
		unresolved: make(map[string]struct{}),
		xfrms:      packcopy_world.NewScanTransforms(le),
	}
}

// reencryptMemo maps each re-encrypted source block to its new ref. The refs of
// an object that is given up must leave it: nothing will hold their blocks once
// the batch's stage is released.
type reencryptMemo struct {
	// refs are the new refs by source ref.
	refs map[block.RefKey]*block.BlockRef
	// added are the source refs of the object under way.
	added []block.RefKey
}

// newReencryptMemo returns an empty memo.
func newReencryptMemo() *reencryptMemo {
	return &reencryptMemo{refs: make(map[block.RefKey]*block.BlockRef)}
}

// add records a re-encrypted block of the object under way.
func (m *reencryptMemo) add(key block.RefKey, ref *block.BlockRef) {
	m.refs[key] = ref
	m.added = append(m.added, key)
}

// keep ends the object under way, whose blocks its new root holds.
func (m *reencryptMemo) keep() { m.added = m.added[:0] }

// giveUp forgets the blocks of the object under way.
func (m *reencryptMemo) giveUp() {
	for _, key := range m.added {
		delete(m.refs, key)
	}
	m.added = m.added[:0]
}

// copyUntypedBlockClosure copies an untyped object's complete block closure
// bottom-up from srcPack into dstStore using the refs recorded in each pack
// entry, preserving Refs and HeldRefs separately and refusing blocks whose
// outgoing references are unknown. xfrm decodes the block, whose bytes correct
// the recorded refs: a pack of an earlier pass may hold a list that names a
// content hash or lacks a child. A listed child the packs lack is an error. One that
// only the bytes name is noted in state.unresolved, since the block may be a file
// whose content looks like a ref. It drops the Git object IDs an old scan recorded as refs: a backup
// publishes only with every true child in its packs, so a SHA-1 ref they lack
// names no block. A pack keeps such an ID when an earlier pass wrote the block
// with its old list.
func copyUntypedBlockClosure(
	ctx context.Context,
	srcStore block.StoreOps,
	xfrm block.Transformer,
	dstStore block.StoreOps,
	ref *block.BlockRef,
	state *verbatimCopy,
) error {
	// Skip empty or already-copied blocks.
	if ref.GetEmpty() {
		return nil
	}
	key := ref.Key()
	if _, ok := state.seen[key]; ok {
		return nil
	}
	state.seen[key] = struct{}{}

	// Read the block and its recorded outgoing refs from the backup pack.
	stored, err := srcStore.GetStoredBlock(ctx, ref)
	if err != nil {
		return err
	}
	if stored == nil {
		return errors.Wrap(block.ErrNotFound, ref.MarshalString())
	}
	if stored.RefsSource == block.RefsUnknown {
		return errors.Errorf("untyped source block %s has unknown outgoing references", ref.MarshalString())
	}
	if err := ref.VerifyData(stored.Data, false); err != nil {
		return errors.Wrapf(err, "verify source block %s", ref.MarshalString())
	}

	// Correct the recorded refs by the block's bytes, when they say anything.
	listed := stored.Refs
	childXfrms := make(map[block.RefKey]block.Transformer)
	if kids, ok := refscan.ReadChildren(xfrm, stored.Data); ok {
		listed = kids.Correct(listed)
		for _, kid := range kids.Refs {
			childXfrms[kid.Key()] = state.xfrms.Child(kids, xfrm, kid)
		}
	}

	// Store children before parents so every referenced block exists in dstStore.
	inList := make(map[block.RefKey]struct{}, len(stored.Refs))
	for _, child := range stored.Refs {
		inList[child.Key()] = struct{}{}
	}
	refs := make([]*block.BlockRef, 0, len(listed))
	for _, child := range listed {
		// Pass over a ref that only the bytes name when the packs lack it.
		if _, ok := inList[child.Key()]; !ok {
			found, err := srcStore.GetBlockExists(ctx, child)
			if err != nil {
				return errors.Wrapf(err, "look up ref %s", child.MarshalString())
			}
			if !found {
				state.unresolved[child.MarshalString()] = struct{}{}
				continue
			}
		}

		// Drop a Git object ID the packs lack.
		if child.IsGitObjectID() {
			found, err := srcStore.GetBlockExists(ctx, child)
			if err != nil {
				return errors.Wrapf(err, "look up git object id %s", child.MarshalString())
			}
			if !found {
				continue
			}
		}

		// Read the child under the transform its ref or the ref's holder names. A
		// child whose conf is not known keeps its recorded refs, as its bytes do
		// not decode.
		childXfrm, ok := childXfrms[child.Key()]
		if !ok {
			childXfrm = xfrm
		}
		if err := copyUntypedBlockClosure(ctx, srcStore, childXfrm, dstStore, child, state); err != nil {
			return err
		}
		refs = append(refs, block.IdentityRef(child))
	}
	putOpts := &block.PutOpts{
		ForceBlockRef: ref.Clone(),
		HashType:      ref.GetHash().GetHashType(),
		Refs:          refs,
		HeldRefs:      stored.HeldRefs,
		RefsKnown:     true,
	}
	_, _, err = dstStore.PutBlock(ctx, stored.Data, putOpts)
	return err
}

// resolveBlockCtor resolves a root block constructor by type ID, falling back
// to optypes.LookupBlockType for prefix-matched types such as sync/app/*.
func resolveBlockCtor(ctx context.Context, rootTypes packcopy_world.RootTypes, typeID string) block.Ctor {
	if typeID == "" {
		return nil
	}
	if ctor, ok := rootTypes[typeID]; ok {
		return ctor
	}
	if bt, err := optypes.LookupBlockType(ctx, typeID); err == nil && bt != nil {
		return bt.Constructor
	}
	return nil
}
