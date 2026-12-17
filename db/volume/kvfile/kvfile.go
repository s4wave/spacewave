package volume_kvfile

import (
	"context"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/go-kvfile"
	kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_kvfile "github.com/s4wave/spacewave/db/store/kvtx/kvfile"
	kvtx_vlogger "github.com/s4wave/spacewave/db/store/kvtx/vlogger"
	common_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/sirupsen/logrus"
)

// ControllerID identifies the KVFile volume controller.
const ControllerID = "hydra/volume/kvfile"

// Version is the version of the KVFile implementation.
var Version = controller.MustParseVersion("0.0.1")

// ctrlDescrip is the controller description.
var ctrlDescrip = "kvfile read-only volume"

// KVFile implements a kvfile backed key/value tx store volume.
type KVFile = common_kvtx.Volume

// NewKVFile builds a new KVFile volume, creating the store.
func NewKVFile(
	ctx context.Context,
	le *logrus.Entry,
	conf *Config,
	rdr *kvfile.Reader,
	closeFn func() error,
) (*KVFile, error) {
	// Build the key encoder for the KVFile volume.
	kvkey, err := kvkey.NewKVKey(conf.GetKvKeyOpts())
	if err != nil {
		return nil, err
	}

	// Wrap the KVFile reader with the configured store logging.
	var s store_kvtx.Store = store_kvtx_kvfile.NewStore(rdr)
	if conf.GetVerbose() {
		s = kvtx_vlogger.NewVLogger(le, s)
	}

	return common_kvtx.NewVolume(
		ctx,
		ControllerID,
		kvkey,
		s,
		conf.GetStoreConfig(),
		conf.GetNoGenerateKey() || conf.GetVolumeConfig().GetNoGenerateKey(),
		true,
		nil,
		closeFn,
	)
}
