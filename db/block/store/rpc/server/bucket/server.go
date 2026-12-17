package block_store_rpc_server_bucket

import (
	"context"
	"regexp"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_rpc_server "github.com/s4wave/spacewave/db/block/rpc/server"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
)

// ControllerID is the controller identifier.
const ControllerID = "hydra/block/store/rpc/server/bucket"

// Version is the controller version.
var Version = controller.MustParseVersion("0.0.1")

// controllerDescrip is the controller description.
var controllerDescrip = "serves bucket via rpc as block store"

// Controller is the bucket block store rpc service controller.
//
// Handles LookupRpcService with the block store endpoints.
type Controller = bifrost_rpc.RpcServiceController

// NewController constructs a new rpc handler controller.
func NewController(b bus.Bus, conf *Config) *Controller {
	// Restrict the service to the configured server IDs, failing closed on an
	// invalid pattern so a bad config never serves every server.
	serverIdRe, err := conf.ParseServerIdRe()
	if err != nil {
		serverIdRe = regexp.MustCompile(`[^\s\S]`)
	}

	return bifrost_rpc.NewRpcServiceController(
		controller.NewInfo(
			ControllerID,
			Version,
			controllerDescrip,
		),
		NewRpcServiceBuilder(b, conf),
		nil,
		false,
		nil,
		[]string{conf.GetServiceId()},
		serverIdRe,
	)
}

// NewRpcServiceBuilder constructs a new rpc service builder from config.
func NewRpcServiceBuilder(b bus.Bus, conf *Config) bifrost_rpc.RpcServiceBuilder {
	return func(ctx context.Context, released func()) (srpc.Invoker, func(), error) {
		// Lookup the bucket.
		bkt, bktRel, err := bucket_lookup.StartBucketRWOperation(ctx, b, &bucket.BucketOpArgs{
			BucketId: conf.GetBucketId(),
			VolumeId: conf.GetVolumeId(),
		})
		if err != nil {
			return nil, nil, err
		}

		// Reject writes server-side unless the config enables the write endpoints.
		var store block.StoreOps = bkt
		if !conf.GetWrite() {
			store = block.NewReadOnlyStore(bkt)
		}

		// Register the bucket block-store service on the RPC mux.
		mux := srpc.NewMux()
		if err := mux.Register(
			block_rpc.NewSRPCBlockStoreHandler(
				block_rpc_server.NewBlockStore(store),
				conf.GetServiceId(),
			),
		); err != nil {
			bktRel()
			return nil, nil, err
		}

		// Transfer the RPC mux and bucket release function to the service caller.
		var handler srpc.Invoker = mux
		return handler, bktRel, nil
	}
}
