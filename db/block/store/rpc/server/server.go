package block_store_rpc_server

import (
	"context"
	"regexp"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_rpc_server "github.com/s4wave/spacewave/db/block/rpc/server"
	block_store "github.com/s4wave/spacewave/db/block/store"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
)

// ControllerID is the controller identifier.
const ControllerID = "hydra/block/store/rpc/server"

// Version is the controller version.
var Version = controller.MustParseVersion("0.0.1")

// controllerDescrip is the controller description.
var controllerDescrip = "serves block store via rpc"

// Controller is the block store rpc service controller.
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
		// Lookup the block store.
		bsv, _, ref, err := block_store.ExLookupFirstBlockStore(ctx, b, conf.GetBlockStoreId(), false, released)
		if err != nil {
			return nil, nil, err
		}

		// Reject writes server-side unless the config enables the write endpoints.
		var store block.StoreOps = bsv
		if !conf.GetWrite() {
			store = block.NewReadOnlyStore(bsv)
		}

		// Register the block store RPC service on the mux and release a failed binding.
		mux := srpc.NewMux()
		if err := mux.Register(
			block_rpc.NewSRPCBlockStoreHandler(
				block_rpc_server.NewBlockStore(store),
				conf.GetServiceId(),
			),
		); err != nil {
			ref.Release()
			return nil, nil, err
		}

		// Transfer the RPC invoker and block store reference cleanup to the caller.
		var handler srpc.Invoker = mux
		return handler, ref.Release, nil
	}
}
