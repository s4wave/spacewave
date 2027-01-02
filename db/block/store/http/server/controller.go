package block_store_http_server

import (
	"context"
	"net/http"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	block_store "github.com/s4wave/spacewave/db/block/store"
	bifrost_http "github.com/s4wave/spacewave/net/http"
)

// ControllerID is the controller identifier.
const ControllerID = "hydra/block/store/http/server"

// Version is the controller version.
var Version = controller.MustParseVersion("0.0.1")

// controllerDescrip is the controller description.
var controllerDescrip = "serves http block store"

// Controller is the block store http server controller.
//
// Handles LookupHTTPHandler with the block store endpoints.
type Controller = bifrost_http.HTTPHandlerController

// NewController constructs a new http handler controller.
func NewController(b bus.Bus, conf *Config) *Controller {
	return bifrost_http.NewHTTPHandlerController(
		controller.NewInfo(
			ControllerID,
			Version,
			controllerDescrip,
		),
		func(ctx context.Context, released func()) (http.Handler, func(), error) {
			// Look up the block store, building the handler again once the store
			// is removed.
			blockStore, _, blockStoreRef, err := block_store.ExLookupFirstBlockStore(ctx, b, conf.GetBlockStoreId(), false, released)
			if err != nil {
				return nil, nil, err
			}

			// Build the HTTP handler and transfer the block-store reference lifetime.
			srv := NewHTTPBlock(blockStore, conf.GetWrite(), conf.GetPathPrefix(), conf.GetForceHashType())
			var handler http.Handler = srv
			return handler, blockStoreRef.Release, nil
		},
		[]string{conf.GetPathPrefix()},
		false,
		nil,
	)
}
