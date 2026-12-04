package block_store_bucket

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		ConfigID,
		Version,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *Config) (controller.Controller, error) {
			// Read the bucket controller configuration.
			// le := le
			// Use the block store ID when no bucket store ID is configured.
			bucketStoreID := cc.GetBucketStoreId()
			if bucketStoreID == "" {
				// default to block store id
				bucketStoreID = cc.GetBlockStoreId()
			}
			// Resolve the configured block store through the controller bus.
			accessBlockStore := block_store.NewAccessBlockStoreViaBusFunc(
				b,
				cc.GetBlockStoreId(),
				cc.GetNotFoundIfIdle(),
			)
			return NewController(bucketStoreID, cc.GetBucketConfig(), accessBlockStore), nil
		},
	)
}
