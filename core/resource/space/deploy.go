package resource_space

import (
	"context"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	plugin_approval "github.com/s4wave/spacewave/core/plugin/approval"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_gzip "github.com/s4wave/spacewave/db/block/transform/gzip"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/hash"
	s4wave_deploy "github.com/s4wave/spacewave/sdk/deploy"
	s4wave_plugin_approval "github.com/s4wave/spacewave/sdk/plugin/approval"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/sirupsen/logrus"
)

// DeployManifests handles the bidirectional manifest-set deployment stream.
func (r *SpaceResource) DeployManifests(strm s4wave_space.SRPCSpaceResourceService_DeployManifestsStream) error {
	// Use the deployment stream lifetime for manifest transfer and publication.
	ctx := strm.Context()

	// Receive the initial request message before inspecting its deployment shape.
	msg, err := strm.Recv()
	if err != nil {
		return errors.Wrap(err, "recv initial request")
	}
	req := msg.GetRequest()
	if req == nil {
		return errors.New("first message must be DeployManifestsRequest")
	}

	// Publish the set, reading each missing block from the stream, and allow
	// its roots on this device.
	if err := r.publishManifestSet(ctx, req.GetObjectKey(), req.GetManifestRefs(), &streamStoreOps{strm: strm}, true); err != nil {
		return sendDeployManifestsResult(strm, err.Error())
	}
	return sendDeployManifestsResult(strm, "")
}

// approveDeployedRoots records the deploying session's ALLOWED decision for
// each manifest root in refs, so the device runs the build its own session
// deployed without asking that session again. Deploying and approving are the
// same authority: a plugin outside the host set may call neither
// (pluginCallerDenied). The decision is the session's on this device only;
// every other device that receives the set still asks its own person.
// publishManifestSet records it after every root is copied, validated and
// checked against the published set, and before the commit, so the device
// never shows the deployed rev awaiting approval and a rejected set leaves no
// decision behind. A resource with no session peer records nothing.
func (r *SpaceResource) approveDeployedRoots(ctx context.Context, manifestID string, refs []*bldr_manifest.ManifestRef) error {
	// Skip without a session peer to decide for.
	if r.sessionPeerID == "" {
		return nil
	}

	// Record ALLOWED for each root under the session's peer.
	approvals, ref, err := plugin_approval.ExLookupPluginApprovals(ctx, r.b)
	if err != nil {
		return errors.Wrap(err, "look up plugin approvals")
	}
	defer ref.Release()
	for _, mref := range refs {
		err := approvals.Set(ctx, r.sessionPeerID, &s4wave_plugin_approval.PluginApproval{
			PluginId:     manifestID,
			ManifestRoot: mref.GetManifestRef().GetRootRef().GetHash().MarshalString(),
			State:        s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED,
		})
		if err != nil {
			return errors.Wrap(err, "approve deployed root")
		}
	}
	return nil
}

// publishManifestSet copies one manifest set from src into this Space and
// publishes it under the manifest store at objectKey in one transaction.
// Only the blocks the Space lacks are read from src. When the Space settings
// pin the plugin, the published artifacts become its installation. With
// approve set, the session's own device allows the set's roots before the
// commit (approveDeployedRoots).
func (r *SpaceResource) publishManifestSet(
	ctx context.Context,
	objectKey string,
	refs []*bldr_manifest.ManifestRef,
	src block.StoreOps,
	approve bool,
) error {
	// Validate the request shape and complete manifest set before touching the World.
	if objectKey == "" {
		return errors.New("object_key is required")
	}
	if len(refs) == 0 {
		return errors.New("manifest_refs is required")
	}

	// Validate the complete request before reading or writing any block.
	manifestID, err := validateManifestSet(refs)
	if err != nil {
		return err
	}

	// Reject a known wrong host before block transfer. Repeat this check in
	// the write transaction.
	engine := r.space.GetWorldEngine()
	ws := world.NewEngineWorldState(engine, false)
	{
		objectState, exists, err := ws.GetObject(ctx, objectKey)
		world.ReleaseObjectState(objectState)
		if err != nil {
			return errors.Wrap(err, "check manifest store")
		} else if exists {
			if err := bldr_manifest_world.CheckManifestStoreType(ctx, ws, objectKey); err != nil {
				return errors.Wrap(err, "manifest store type")
			}
			if err := checkManifestSetSupersedes(ctx, ws, objectKey, manifestID, refs); err != nil {
				return err
			}
		}
	}

	// Copy and validate every manifest DAG before opening the transaction,
	// staged until the transaction links the copies.
	stage, err := engine.StageWorldState(ctx)
	if err != nil {
		return errors.Wrap(err, "stage world state")
	}
	defer stage.Release()

	// Buffer the copies into the staged storage.
	cursor, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		return errors.Wrap(err, "build storage cursor")
	}
	defer cursor.Release()
	dest := block.NewBufferedStoreWithSettings(ctx, cursor.GetBlockStore(), &block.BufferedStoreSettings{
		MaxPendingEntries: 128,
		MaxPendingBytes:   4 << 20,
	})

	// Copy each manifest DAG from the source.
	visited := make(map[string]bool)
	storedRefs := make([]*bucket.ObjectRef, len(refs))
	for i, ref := range refs {
		if err := ctx.Err(); err != nil {
			return err
		}
		xfrm, err := newManifestTransformer(r.le, ref.GetManifestRef())
		if err != nil {
			return errors.Wrapf(err, "manifest_refs[%d] transform", i)
		}
		rootRef := ref.GetManifestRef().GetRootRef()
		if err := copyBlockWithTransform(ctx, rootRef, bldr_manifest.NewManifestBlock, src, dest, xfrm, visited); err != nil {
			return errors.Wrapf(err, "manifest_refs[%d] block copy", i)
		}
		if err := validateCopiedManifest(ctx, dest, rootRef, ref.GetMeta(), xfrm); err != nil {
			return errors.Wrapf(err, "manifest_refs[%d] copied manifest", i)
		}
		storedRefs[i] = &bucket.ObjectRef{
			BucketId:              r.space.GetWorldEngineBucketID(),
			RootRef:               rootRef,
			TransformConf:         ref.GetManifestRef().GetTransformConf(),
			TransformConfId:       ref.GetManifestRef().GetTransformConfId(),
			EarlierTransformConfs: ref.GetManifestRef().GetEarlierTransformConfs(),
		}
	}

	// Make every copied block durable before publishing references to the set.
	if _, err := dest.Sync(ctx); err != nil {
		return errors.Wrap(err, "sync manifest blocks")
	}
	if approve {
		if err := r.approveDeployedRoots(ctx, manifestID, refs); err != nil {
			return err
		}
	}

	// Publish the host, child objects, and graph edges in one transaction.
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		return errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()
	txws := world.WorldState(tx)

	// Authoritatively verify or create the host store inside this transaction.
	{
		objectState2, exists, err := txws.GetObject(ctx, objectKey)
		world.ReleaseObjectState(objectState2)
		if err != nil {
			return errors.Wrap(err, "check manifest store in transaction")
		} else if exists {
			if err := bldr_manifest_world.CheckManifestStoreType(ctx, txws, objectKey); err != nil {
				return errors.Wrap(err, "manifest store type in transaction")
			}
			if err := checkManifestSetSupersedes(ctx, txws, objectKey, manifestID, refs); err != nil {
				return err
			}
		} else if _, err := bldr_manifest_world.CreateManifestStore(ctx, txws, objectKey); err != nil {
			return errors.Wrap(err, "create manifest store")
		}
	}

	// Mutate deterministic child Manifest objects and their host edges.
	for i := range refs {
		childKey := bldr_manifest.NewManifestArtifactKey(storedRefs[i])
		// Store the exact copied reference at the deterministic child key.
		if _, _, err := bldr_manifest_world.SetManifest(ctx, txws, "", childKey, storedRefs[i]); err != nil {
			return errors.Wrapf(err, "set manifest_refs[%d]", i)
		}

		// Link the host to this child under the shared manifest ID.
		if err := txws.SetGraphQuad(ctx, bldr_manifest_world.NewManifestQuad(objectKey, childKey, manifestID)); err != nil {
			return errors.Wrapf(err, "link manifest_refs[%d]", i)
		}
	}

	// A deploy becomes the Space's installation for each platform it
	// publishes. When the Space settings pin the plugin, repin every
	// deployed artifact in this transaction, exactly as a Forge plugin
	// build does.
	{
		settings, err := space_world.LookupSpaceSettingsBody(ctx, txws)
		if err != nil {
			return errors.Wrap(err, "read space settings")
		}
		if settings != nil && len(settings.GetPluginInstallations()[manifestID].GetManifestKeys()) != 0 {
			for i := range refs {
				key := bldr_manifest.NewManifestArtifactKey(storedRefs[i])
				if _, err := space_world_ops.InstallSpacePlugin(ctx, txws, "", manifestID, key, time.Now()); err != nil {
					return errors.Wrapf(err, "install manifest_refs[%d]", i)
				}
			}
		}
	}

	// A Space that sets a build retain count keeps only the plugin's newest
	// builds and the ones its settings pin after the repin above. World GC
	// frees the unlinked builds' blocks.
	pruned, err := space_world_ops.PrunePluginBuilds(ctx, txws, objectKey, manifestID)
	if err != nil {
		return errors.Wrap(err, "prune superseded builds")
	}

	// Commit is the publication point. Sync and the result may be ambiguous
	// after the commit.
	if err := tx.Commit(ctx); err != nil {
		return errors.Wrap(err, "commit manifest set")
	}
	if _, err := engine.Sync(ctx); err != nil {
		return errors.Wrap(err, "sync manifest set")
	}
	r.le.WithField("manifest-id", manifestID).WithField("object-key", objectKey).
		WithField("pruned-builds", len(pruned)).
		Info("deploy manifest set complete")
	return nil
}

func validateManifestSet(refs []*bldr_manifest.ManifestRef) (string, error) {
	var manifestID string
	platforms := make(map[string]struct{}, len(refs))
	for i, ref := range refs {
		if ref == nil {
			return "", errors.Errorf("manifest_refs[%d] is required", i)
		}
		if err := ref.Validate(); err != nil {
			return "", errors.Wrapf(err, "manifest_refs[%d]", i)
		}
		if ref.GetManifestRef().GetRootRef().GetEmpty() {
			return "", errors.Errorf("manifest_refs[%d] root_ref is required", i)
		}
		id := ref.GetMeta().GetManifestId()
		if manifestID == "" {
			manifestID = id
		} else if id != manifestID {
			return "", errors.Errorf("manifest_refs[%d] has manifest ID %q, want %q", i, id, manifestID)
		}
		if _, err := bldr_platform.ParsePlatform(ref.GetMeta().GetPlatformId()); err != nil {
			return "", errors.Wrapf(err, "manifest_refs[%d] platform", i)
		}
		platformID := ref.GetMeta().GetPlatformId()
		if _, ok := platforms[platformID]; ok {
			return "", errors.Errorf("manifest_refs[%d] duplicates platform %q", i, platformID)
		}
		platforms[platformID] = struct{}{}
	}
	return manifestID, nil
}

// checkManifestSetSupersedes rejects a build the Space already holds at or
// above for the same platform. Any deploy the check admits runs: a deploy
// repins the installation for each platform it publishes, and a lower build
// is refused rather than published without effect. Redeploying the same
// build is allowed.
func checkManifestSetSupersedes(
	ctx context.Context,
	ws world.WorldState,
	objectKey, manifestID string,
	refs []*bldr_manifest.ManifestRef,
) error {
	deployed, _, err := bldr_manifest_world.CollectManifestsForManifestID(ctx, ws, manifestID, nil, objectKey)
	if err != nil {
		return errors.Wrap(err, "collect deployed manifests")
	}
	for _, ref := range refs {
		meta := ref.GetMeta()
		for _, current := range deployed {
			if current.Manifest.GetMeta().GetPlatformId() != meta.GetPlatformId() ||
				current.GetRev() < meta.GetRev() ||
				current.ManifestRef.GetRootRef().EqualsRef(ref.GetManifestRef().GetRootRef()) {
				continue
			}
			return errors.Errorf(
				"%s %s rev %d would not run: the Space already holds rev %d; raise the manifest rev above it and rebuild",
				manifestID, meta.GetPlatformId(), meta.GetRev(), current.GetRev(),
			)
		}
	}
	return nil
}

// newManifestTransformer returns the transformer of the manifest head ref
// names, which resolves the transform id of a block ref to the earlier conf
// of the head it names, or nil for a manifest stored raw.
func newManifestTransformer(le *logrus.Entry, head *bucket.ObjectRef) (block.Transformer, error) {
	// A head with no conf stores raw blocks.
	if len(head.GetTransformConf().GetSteps()) == 0 && head.GetTransformConfId() == 0 {
		return nil, nil
	}

	// Manifest blocks are gzip compressed.
	sfs := block_transform.NewStepFactorySet()
	sfs.AddStepFactory(transform_gzip.NewStepFactory())
	return block_transform.NewTransformerForHead(controller.ConstructOpts{Logger: le}, sfs, head)
}

func validateCopiedManifest(
	ctx context.Context,
	dest block.StoreOps,
	rootRef *block.BlockRef,
	meta *bldr_manifest.ManifestMeta,
	xfrm block.Transformer,
) error {
	// Load and validate the copied Manifest against its advertised metadata.
	data, found, err := dest.GetBlock(ctx, rootRef)
	if err != nil {
		return err
	}
	if !found {
		return block.ErrNotFound
	}
	if xfrm != nil {
		data, err = xfrm.DecodeBlock(data)
		if err != nil {
			return err
		}
	}
	manifest := bldr_manifest.NewManifest(nil, "")
	if err := manifest.UnmarshalVT(data); err != nil {
		return err
	}
	if !manifest.GetMeta().EqualVT(meta) {
		return errors.New("metadata differs from copied Manifest")
	}
	return manifest.Validate()
}

// sendDeployManifestsResult sends a result and closes the stream.
func sendDeployManifestsResult(strm s4wave_space.SRPCSpaceResourceService_DeployManifestsStream, errMsg string) error {
	return strm.SendAndClose(&s4wave_deploy.DeployManifestsMessage{
		Body: &s4wave_deploy.DeployManifestsMessage_Result{
			Result: &s4wave_deploy.DeployManifestsResult{Error: errMsg},
		},
	})
}

// copyBlockDAGWithTransform copies all blocks reachable from rootRef from src
// to dest, decoding blocks with xfrm before protobuf unmarshal for DAG traversal.
// Raw (possibly compressed) data is written to dest as-is to preserve block refs.
func copyBlockDAGWithTransform(
	ctx context.Context,
	rootRef *block.BlockRef,
	rootCtor block.Ctor,
	src block.StoreOps,
	dest block.StoreOps,
	xfrm block.Transformer,
) error {
	if rootRef.GetEmpty() {
		return nil
	}
	visited := make(map[string]bool)
	return copyBlockWithTransform(ctx, rootRef, rootCtor, src, dest, xfrm, visited)
}

// copyBlockWithTransform copies a single block and recursively copies its children.
func copyBlockWithTransform(
	ctx context.Context,
	ref *block.BlockRef,
	ctor block.Ctor,
	src, dest block.StoreOps,
	xfrm block.Transformer,
	visited map[string]bool,
) error {
	// Skip an empty block reference during manifest traversal.
	if ref.GetEmpty() {
		return nil
	}

	// Visit each manifest block reference only once.
	refStr := ref.MarshalString()
	if visited[refStr] {
		return nil
	}
	visited[refStr] = true

	// Check if the block is already in dest.
	exists, err := dest.GetBlockExists(ctx, ref)
	if err != nil {
		return errors.Wrapf(err, "check block exists: %s", refStr)
	}

	// Read the manifest block bytes from the destination or stream source.
	// Each store checks the bytes it returns against ref.
	var data []byte
	if exists {
		var found bool
		data, found, err = dest.GetBlock(ctx, ref)
		if err != nil {
			return errors.Wrapf(err, "get existing block: %s", refStr)
		}
		if !found {
			return errors.Wrapf(block.ErrNotFound, "existing block: %s", refStr)
		}
	} else {
		var found bool
		// Read raw (possibly compressed) data from source.
		data, found, err = src.GetBlock(ctx, ref)
		if err != nil {
			return errors.Wrapf(err, "get block: %s", refStr)
		}
		if !found {
			return errors.Wrapf(block.ErrNotFound, "block: %s", refStr)
		}
	}

	// Decode before writing so the write records the block's refs. No
	// constructor means the copy cannot traverse children (leaf copy). A ref
	// with a transform id decodes under the conf the id names among those of
	// the block that holds it.
	var blk block.Block
	if ctor != nil {
		xfrm, err = block.ResolveRefTransformer(xfrm, ref)
		if err != nil {
			return errors.Wrapf(err, "resolve transform: %s", refStr)
		}
		decoded := data
		if xfrm != nil {
			decoded, err = xfrm.DecodeBlock(data)
			if err != nil {
				return errors.Wrapf(err, "decode block: %s", refStr)
			}
		}
		blk = ctor()
		if err := blk.UnmarshalVT(decoded); err != nil {
			return errors.Wrapf(err, "unmarshal block: %s", refStr)
		}
	}
	edges, err := block.ExtractEdges(blk)
	if err != nil {
		return errors.Wrapf(err, "get block refs: %s", refStr)
	}

	// Write raw data to dest and require content identity. Put a block dest
	// holds too: presence does not establish ownership, and the put is what
	// holds it and its children for the manifest.
	puts := &block.PutOpts{
		ForceBlockRef: block.IdentityRef(ref),
		Refs:          block.IdentityRefs(edges.Walk),
		HeldRefs:      block.IdentityRefs(edges.Held),
		RefsKnown:     blk != nil,
	}
	if _, _, err := dest.PutBlock(ctx, data, puts); err != nil {
		return errors.Wrapf(err, "put block: %s", refStr)
	}
	if blk == nil {
		return nil
	}

	return followBlockGraphWithTransform(ctx, blk, src, dest, xfrm, visited)
}

// followBlockGraphWithTransform follows refs on a block or sub-block and then
// descends through any nested sub-blocks. UnixFS directory children sit behind
// FSNode -> DirentSlice -> Dirent -> NodeRef, so checking only one sub-block
// level drops file nodes from deployed manifests.
func followBlockGraphWithTransform(
	ctx context.Context,
	blk any,
	src, dest block.StoreOps,
	xfrm block.Transformer,
	visited map[string]bool,
) error {
	if withRefs, ok := blk.(block.BlockWithRefs); ok {
		refs, err := withRefs.GetBlockRefs()
		if err != nil {
			return errors.Wrap(err, "get block refs")
		}
		for id, childRef := range refs {
			childCtor := withRefs.GetBlockRefCtor(id)
			if err := copyBlockWithTransform(ctx, childRef, childCtor, src, dest, xfrm, visited); err != nil {
				return err
			}
		}
	}

	if withSubBlocks, ok := blk.(block.BlockWithSubBlocks); ok {
		for _, sub := range withSubBlocks.GetSubBlocks() {
			if sub == nil || sub.IsNil() {
				continue
			}
			if err := followBlockGraphWithTransform(ctx, sub, src, dest, xfrm, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateBlockResponseRef requires the response to identify the requested block exactly.
func validateBlockResponseRef(want, got *block.BlockRef) error {
	if got == nil || !got.EqualsRef(want) {
		gotString := "<nil>"
		if got != nil {
			gotString = got.MarshalString()
		}
		return errors.Errorf("block response ref mismatch: got %s, want %s", gotString, want.MarshalString())
	}
	return nil
}

// streamStoreOps implements block.StoreOps by requesting blocks over the stream.
type streamStoreOps struct {
	strm s4wave_space.SRPCSpaceResourceService_DeployManifestsStream
}

// GetHashType returns the preferred hash type for the store.
func (s *streamStoreOps) GetHashType() hash.HashType {
	return 0
}

// GetSupportedFeatures returns the native feature bitset.
func (s *streamStoreOps) GetSupportedFeatures() block.StoreFeature {
	return 0
}

// GetBlock requests a block from the client over the stream. The bytes come
// from the deploying client, so GetBlock checks them against ref and returns
// ErrBlockCorrupt on a mismatch.
func (s *streamStoreOps) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Request the manifest block while the deployment stream is active.
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	err := s.strm.Send(&s4wave_deploy.DeployManifestsMessage{
		Body: &s4wave_deploy.DeployManifestsMessage_BlockRequest{
			BlockRequest: &s4wave_deploy.BlockRequest{
				Ref: ref,
			},
		},
	})
	if err != nil {
		return nil, false, errors.Wrap(err, "send block request")
	}

	// Receive the deployment response.
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	msg, err := s.strm.Recv()
	if err != nil {
		return nil, false, errors.Wrap(err, "recv block response")
	}

	// Validate the response before returning its block bytes.
	resp := msg.GetBlockResponse()
	if resp == nil {
		return nil, false, errors.New("expected BlockResponse")
	}
	if err := validateBlockResponseRef(ref, resp.GetRef()); err != nil {
		return nil, false, err
	}
	if resp.GetNotFound() {
		return nil, false, nil
	}
	if err := block.VerifyRead(ref, resp.GetData(), ""); err != nil {
		return nil, false, err
	}
	return resp.GetData(), true, nil
}

// GetStoredBlock serves the block without refs because this store keeps
// block bytes without their refs.
func (s *streamStoreOps) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return block.GetBlockWithoutRefs(ctx, s, ref)
}

// GetBlockExists checks if a block exists.
// GetBlockExists always returns false to let the copy function fetch from
// source.
func (s *streamStoreOps) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	return false, nil
}

// GetBlockExistsBatch returns false for every ref to force source reads.
func (s *streamStoreOps) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return make([]bool, len(refs)), nil
}

// BeginReadOperation returns the stream source as the scoped read handle.
func (s *streamStoreOps) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// PutBlock is not used on the source side.
func (s *streamStoreOps) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	return nil, false, block_store.ErrReadOnly
}

// PutBlockBatch is not used on the source side.
func (s *streamStoreOps) PutBlockBatch(_ context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	return nil, block_store.ErrReadOnly
}

// StatBlock returns metadata about a block without reading its data.
// StatBlock returns nil, nil (unsupported on the stream source).
func (s *streamStoreOps) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	return nil, nil
}

// RmBlock is not used on the source side.
func (s *streamStoreOps) RmBlock(ctx context.Context, ref *block.BlockRef) error {
	return block_store.ErrReadOnly
}

// Sync reports always-durable: the stream source holds no buffered writes.
func (s *streamStoreOps) Sync(_ context.Context) (bool, error) {
	return true, nil
}

// GetRoot reports that no name is held: this source holds no roots.
func (s *streamStoreOps) GetRoot(context.Context, string) (*block.BlockRef, error) {
	return nil, nil
}

// ListRoots reports no roots.
func (s *streamStoreOps) ListRoots(context.Context, string, func(block.NamedRoot) error) error {
	return nil
}

// SetRoots is not used on the source side.
func (s *streamStoreOps) SetRoots(context.Context, []*block.PutBatchEntry, []block.NamedRoot) error {
	return block_store.ErrReadOnly
}

// _ is a type assertion
var _ block.StoreOps = (*streamStoreOps)(nil)
