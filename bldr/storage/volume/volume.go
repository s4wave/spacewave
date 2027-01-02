package storage_volume

import (
	"context"
	"io/fs"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/bldr/storage"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// ControllerID identifies the storage volume controller.
const ControllerID = "bldr/storage/volume"

// Version is the version of the redis implementation.
var Version = controller.MustParseVersion("0.0.1")

// BuildVolumeControllerConfig builds a new storage volume config by accessing the Storage on the bus.
func BuildVolumeControllerConfig(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	conf *Config,
) (config.Config, storage.Storage, error) {
	volumeConf, av, _, ref, err := bus.ExecOneOffWithXfrmTyped(
		ctx,
		b,
		storage.NewLookupStorage(conf.GetStorageId()),
		nil,
		nil,
		func(val directive.TypedAttachedValue[storage.LookupStorageValue]) (config.Config, bool, error) {
			// true above sets waitOne (wait for at least one)
			volConf, err := val.GetValue().BuildVolumeConfig(conf.GetStorageVolumeId(), conf.GetVolumeConfig())
			if err != nil {
				return nil, false, err
			}
			if volConf == nil {
				return nil, false, nil
			}
			return volConf, true, nil
		},
	)
	// Release the LookupStorage once the lookup matches the storage.
	if ref != nil {
		ref.Release()
	}
	if err != nil {
		return nil, nil, err
	}

	// st is the selected storage
	return volumeConf, av.GetValue(), nil
}

// BuildVolumeController executes BuildVolumeControllerConfig followed by ExLoadFactoryByConfig then constructs the controller.
func BuildVolumeController(ctx context.Context, le *logrus.Entry, b bus.Bus, conf *Config) (volume.Controller, storage.Storage, error) {
	// Resolve the storage selection into a volume controller configuration.
	volConf, st, err := BuildVolumeControllerConfig(ctx, le, b, conf)
	if err != nil {
		return nil, nil, err
	}

	// Retain the factory that constructs the selected volume controller.
	factory, factoryRef, err := resolver.ExLoadFactoryByConfig(ctx, b, volConf)
	if err != nil {
		return nil, nil, err
	}
	defer factoryRef.Release()

	// Construct the selected volume controller with its storage logger.
	ctrl, err := factory.Construct(ctx, volConf, controller.ConstructOpts{
		Logger: le,
	})
	if err != nil {
		return nil, nil, err
	}

	// Require a volume controller before returning the selected storage.
	volCtrl, volCtrlOk := ctrl.(volume.Controller)
	if !volCtrlOk {
		_ = ctrl.Close()
		return nil, nil, errors.Errorf("storage %q returned volume config that was not a volume controller: %s", conf.GetStorageId(), volConf.GetConfigID())
	}

	return volCtrl, st, err
}

// ExecVolumeController executes the volume controller on the bus and returns the volume controller.
func ExecVolumeController(ctx context.Context, b bus.Bus, conf *Config) (volume.Controller, directive.Reference, error) {
	volCtrl, _, ref, err := loader.WaitExecControllerRunningTyped[volume.Controller](
		ctx,
		b,
		resolver.NewLoadControllerWithConfig(conf),
		nil,
	)
	return volCtrl, ref, err
}

// DeleteVolume removes the backing store of the volume conf names without
// opening it, so it never creates one: it selects the storage
// BuildVolumeControllerConfig would and calls its DeleteVolume. A volume
// that is already gone is no error. The volume must not be open.
func DeleteVolume(ctx context.Context, b bus.Bus, conf *Config) error {
	// Select the storage that handles the volume without creating backing state.
	st, err := selectStorageForDelete(ctx, b, conf)
	if err != nil {
		return err
	}

	// Remove its backing store.
	if err := st.DeleteVolume(ctx, conf.GetStorageVolumeId()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// selectStorageForDelete selects the storage for conf without invoking
// BuildVolumeConfig on storages implementing storage.VolumeMatcher.
func selectStorageForDelete(ctx context.Context, b bus.Bus, conf *Config) (storage.Storage, error) {
	selected, _, _, ref, err := bus.ExecOneOffWithXfrmTyped(
		ctx,
		b,
		storage.NewLookupStorage(conf.GetStorageId()),
		nil,
		nil,
		func(val directive.TypedAttachedValue[storage.LookupStorageValue]) (storage.Storage, bool, error) {
			// Check storages implementing VolumeMatcher without creating backing state.
			st := val.GetValue()
			if matcher, ok := unwrapVolumeMatcher(st); ok {
				handles, err := matcher.CanHandleVolume(conf.GetStorageVolumeId())
				if err != nil {
					return nil, false, err
				}
				if !handles {
					return nil, false, nil
				}
				return st, true, nil
			}

			// Fall back to BuildVolumeConfig for storages that do not create state on probe.
			volConf, err := st.BuildVolumeConfig(conf.GetStorageVolumeId(), conf.GetVolumeConfig())
			if err != nil {
				return nil, false, err
			}
			if volConf == nil {
				return nil, false, nil
			}
			return st, true, nil
		},
	)
	if ref != nil {
		ref.Release()
	}
	if err != nil {
		return nil, err
	}
	return selected, nil
}

// unwrapVolumeMatcher unwraps storage wrappers to locate an optional VolumeMatcher.
func unwrapVolumeMatcher(st storage.Storage) (storage.VolumeMatcher, bool) {
	type storageUnwrapper interface {
		Unwrap() storage.Storage
	}
	for st != nil {
		if matcher, ok := st.(storage.VolumeMatcher); ok {
			return matcher, true
		}
		wrapper, ok := st.(storageUnwrapper)
		if !ok {
			return nil, false
		}
		next := wrapper.Unwrap()
		if next == st {
			return nil, false
		}
		st = next
	}
	return nil, false
}
