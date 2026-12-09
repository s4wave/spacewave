package plugin_host_scheduler

import (
	"context"
	"io"
	"regexp"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_manifest_materializer "github.com/s4wave/spacewave/bldr/manifest/materializer"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_rpc_server "github.com/s4wave/spacewave/db/block/rpc/server"
	bucket "github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/s4wave/spacewave/net/util/randstring"
)

// materializerReadAhead amortizes bulk copying over 10 MiB range fetches.
// The source store retains its cache, transport caps, and foreground policy.
const materializerReadAhead = 10 << 20

// materializeManifest copies the selected manifest from src to dest through the
// materializer plugin's typed streaming service.
//
// The caller retains both cursors for the whole call, and dest writes through
// storage that holds what it stores, such as a World stage, until the caller
// references the copied root. The scheduler serves the source encoded blocks to
// the plugin, and stores the destination encoded blocks for it into dest, over
// two request-scoped BlockStore RPC services registered on the scheduler bus
// under random service IDs, restricted to RPCs originating from the named
// plugin. The plugin writes only through the destination service, so every
// block it copies is held by dest's storage from its put on. The request
// carries the resolved source transform configuration inline and the
// destination transform configuration.
//
// The response stream carries coalesced logical statistics and exactly one
// terminal successful message with the copied root. The helper requires that
// terminal root and a clean stream EOF before returning success, and returns
// the last observed statistics on every path. There is no fallback to native
// copying on RPC failure: the caller's routine owns retry. The helper performs
// no World mutation.
func (c *Controller) materializeManifest(
	ctx context.Context,
	pluginID string,
	dest, src *bucket_lookup.Cursor,
	concurrency int,
) (*bucket.ObjectRef, bucket_lookup.ObjectCopyStats, error) {
	// Retain the latest copy statistics across every return path.
	var stats bucket_lookup.ObjectCopyStats

	// Run the whole operation on a child context so the request-scoped source
	// service and the resolved plugin client release together on any exit.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Serve the source encoded blocks, and the destination store, over
	// request-scoped BlockStore RPC services, reachable only by this plugin
	// for the duration of the copy. Every source read it serves is background
	// work, so the copy yields to foreground reads on the source store. The
	// destination answers a stored existence check from its raw bucket, so the
	// plugin's proofs never count a block the transaction store only keeps.
	sourceID := randstring.RandomIdentifier(16)
	destID := randstring.RandomIdentifier(16)
	mux := srpc.NewMux()
	if err := mux.Register(block_rpc.NewSRPCBlockStoreHandler(
		block_rpc_server.NewBlockStoreWithPolicy(src.GetBlockStore(), block_rpc_server.ReadPolicy{
			ReadAheadBytes: materializerReadAhead,
			Background:     true,
		}),
		sourceID,
	)); err != nil {
		return nil, stats, errors.Wrap(err, "register source block store rpc handler")
	}
	if err := mux.Register(block_rpc.NewSRPCBlockStoreHandler(block_rpc_server.NewKeepingBlockStore(dest.GetBlockStore(), dest.GetRawBucket()), destID)); err != nil {
		return nil, stats, errors.Wrap(err, "register destination block store rpc handler")
	}

	// Accept the plugin's direct server identity and, when the plugin runs in
	// a browser worker, the exact web-worker identity carrying the scheduler's
	// instance key (with optional generation suffix). Both alternatives are
	// anchored and fully escaped.
	workerPrefix := regexp.QuoteMeta("web-worker/" + bldr_plugin.PluginServerID(pluginID, c.conf.GetInstanceKey()))
	serverIDRe := regexp.MustCompile(
		"^(" +
			regexp.QuoteMeta(bldr_plugin.PluginServerID(pluginID, "")) +
			"|" +
			workerPrefix + `(//?generation/[^/]+)?` +
			")$",
	)
	storeCtrl := bifrost_rpc.NewRpcServiceController(
		controller.NewInfo(
			ControllerID+"/materialize-manifest/"+sourceID,
			Version,
			"request-scoped block stores for the materializer plugin",
		),
		func(_ context.Context, _ func()) (srpc.Invoker, func(), error) {
			return mux, nil, nil
		},
		nil,
		false,
		nil,
		[]string{sourceID, destID},
		serverIDRe,
	)
	relStoreCtrl, err := c.bus.AddController(ctx, storeCtrl, nil)
	if err != nil {
		return nil, stats, errors.Wrap(err, "add block store rpc controller")
	}
	defer relStoreCtrl()

	// Build the typed request. The source ref carries its resolved inline
	// transform configuration instead of a transform conf ref, and the
	// destination keeps its bucket while selecting the plugin-host volume
	// for lookups.
	sourceRef := src.RefWithInlineTransform(src.GetRefWithOpArgs())

	// Point the destination at the plugin-host proxy volume.
	destOpArgs := dest.GetOpArgs()
	destOpArgs.VolumeId = bldr_plugin.PluginVolumeID

	// Address the materializer service inside the plugin.
	materializerServiceID := bldr_plugin.PluginServiceID(pluginID, bldr_manifest_materializer.SRPCMaterializerServiceID)
	req := &bldr_manifest_materializer.MaterializeManifestRequest{
		Source:                   sourceRef,
		Destination:              destOpArgs,
		DestinationTransformConf: dest.RefWithInlineTransform(dest.GetRef()).TransformConf,
		Concurrency:              uint32(concurrency), //nolint:gosec // concurrency comes from the uint32 scheduler setting and the positive default.
		SourceServiceId:          bldr_plugin.HostServiceIDPrefix + sourceID,
		DestinationServiceId:     bldr_plugin.HostServiceIDPrefix + destID,
	}

	// Retain the materializer once for the scheduler execution so retry
	// attempts reuse the warm worker instead of tearing it down and respawning.
	c.ensureMaterializerRetained(pluginID)

	// Resolve the materializer plugin's RPC client. The lookup demands the
	// plugin through the existing scheduler WaitPluginClient path. Cancel
	// the operation if the resolved client becomes invalid.
	clientSet, _, clientsRef, err := bifrost_rpc.ExLookupRpcClientSet(ctx, c.bus, materializerServiceID, "", true, cancel)
	if err != nil {
		return nil, stats, errors.Wrap(err, "resolve materializer rpc client")
	}
	defer clientsRef.Release()
	client := bldr_manifest_materializer.NewSRPCMaterializerClientWithServiceID(clientSet, materializerServiceID)

	// Send the typed request and receive coalesced progress responses until
	// the stream ends, retaining the latest statistics and terminal root.
	strm, err := client.MaterializeManifest(ctx, req)
	if err != nil {
		return nil, stats, errors.Wrap(err, "open materialize manifest stream")
	}
	defer strm.Close()

	// Collect the latest statistics and terminal copied root from the stream.
	var copiedRef *bucket.ObjectRef
	for {
		resp, err := strm.Recv()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return nil, stats, errors.Wrap(err, "receive materialize manifest response")
			}
			break
		}

		// Retain the latest coalesced statistics.
		if wireStats := resp.GetStats(); wireStats.SizeVT() != 0 {
			stats = bucket_lookup.ObjectCopyStats{
				BlocksSeen:         wireStats.GetBlocksSeen(),
				BlocksCopied:       wireStats.GetBlocksCopied(),
				BlocksExisting:     wireStats.GetBlocksExisting(),
				BlocksWritten:      wireStats.GetBlocksWritten(),
				BlocksDeduped:      wireStats.GetBlocksDeduped(),
				SubtreesSkipped:    wireStats.GetSubtreesSkipped(),
				LogicalSourceBytes: wireStats.GetLogicalSourceBytes(),
			}
		}

		// Retain the terminal copied root.
		if resp.GetCopiedRef().SizeVT() != 0 {
			copiedRef = resp.GetCopiedRef()
		}
	}

	// Accept only a clean end of stream with a non-empty terminal root.
	if err := ctx.Err(); err != nil {
		return nil, stats, err
	}
	if copiedRef == nil {
		return nil, stats, errors.New("materializer stream ended without a copied root")
	}
	if copiedRef.GetRootRef().GetEmpty() {
		return nil, stats, errors.New("materializer copied root has an empty root block ref")
	}

	// Copying preserves block encoding, so the copied root must match the source.
	if !copiedRef.GetRootRef().EqualsRef(sourceRef.GetRootRef()) {
		return nil, stats, errors.Errorf(
			"materializer copied root %s does not match source root %s",
			copiedRef.GetRootRef().MarshalString(),
			sourceRef.GetRootRef().MarshalString(),
		)
	}
	return copiedRef, stats, nil
}
