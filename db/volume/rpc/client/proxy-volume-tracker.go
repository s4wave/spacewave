package volume_rpc_client

import (
	"context"
	"sync"
	"time"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	rpc_block "github.com/s4wave/spacewave/db/block/rpc"
	rpc_bucket "github.com/s4wave/spacewave/db/bucket/store/rpc"
	rpc_object "github.com/s4wave/spacewave/db/object/rpc"
	"github.com/s4wave/spacewave/db/volume"
	volume_rpc "github.com/s4wave/spacewave/db/volume/rpc"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

// proxyVolumeTracker tracks a ProxyVolume.
type proxyVolumeTracker struct {
	// c is the controller.
	c *Controller
	// le is the logger.
	le *logrus.Entry
	// volumeID is the volume identifier.
	volumeID string
	// proxyVolCtr contains the proxy volume controller.
	proxyVolCtr *ccontainer.CContainer[*ProxyVolumeController]
}

// newProxyVolumeTracker constructs a new proxy volume tracker routine.
func (c *Controller) newProxyVolumeTracker(key string) (keyed.Routine, *proxyVolumeTracker) {
	tr := &proxyVolumeTracker{
		c:           c,
		le:          c.le.WithField("volume-id", key),
		volumeID:    key,
		proxyVolCtr: ccontainer.NewCContainer[*ProxyVolumeController](nil),
	}
	return tr.execute, tr
}

// execute executes the proxy volume tracker.
// manages retry + backoff if something goes wrong.
func (t *proxyVolumeTracker) execute(ctx context.Context) error {
	// Configure proxy volume logging and the retry policy for controller failures.
	le := t.le
	backoffOpts := t.c.cc.GetBackoff()
	if backoffOpts.GetEmpty() {
		backoffOpts = &backoff.Backoff{
			BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
			Exponential: &backoff.Exponential{
				InitialInterval: 250,
				Multiplier:      2,
				MaxInterval:     5000,
			},
		}
	}

	// Run proxy volume controller attempts until cancellation or exhausted backoff.
	bo := backoffOpts.Construct()
	for {
		select {
		case <-ctx.Done():
			return context.Canceled
		default:
		}

		le.Debug("starting proxy volume controller")
		err := t.executeOnce(ctx, le, bo.Reset)
		t.proxyVolCtr.SetValue(nil)
		if err != nil && err != context.Canceled {
			nextBo := bo.NextBackOff()
			le.
				WithError(err).
				WithField("backoff", nextBo.String()).
				Warn("proxy volume controller exited with error")
			if nextBo == backoff.Stop {
				return err
			}
			afterTimer := time.NewTimer(nextBo)
			select {
			case <-ctx.Done():
				return context.Canceled
			case <-afterTimer.C:
			}
		} else {
			le.Debug("proxy volume controller exited without an error")
		}
	}
}

// executeOnce executes the proxy volume controller once.
func (t *proxyVolumeTracker) executeOnce(ctx context.Context, le *logrus.Entry, success func()) error {
	// build client for the AccessVolumes service
	volumeID := t.volumeID
	clientSet, _, clientSetRef, err := bifrost_rpc.ExLookupRpcClientSet(
		ctx,
		t.c.bus,
		t.c.cc.GetServiceId(),
		t.c.cc.GetClientId(),
		true,
		nil,
	)
	if err != nil {
		return err
	}
	defer clientSetRef.Release()

	// Route the proxy volume services through the selected RPC client set.
	accessVolumes := volume_rpc.NewSRPCAccessVolumesClientWithServiceID(clientSet, t.c.cc.GetServiceId())
	openStreamFn := rpcstream.NewRpcStreamOpenStream(accessVolumes.VolumeRpc, volumeID, false)
	volClient := srpc.NewClient(openStreamFn)

	// call WatchVolumeInfo to detect when the volume controller needs
	// rebuilding
	infoClient, err := accessVolumes.WatchVolumeInfo(ctx, &volume_rpc.WatchVolumeInfoRequest{
		VolumeId: volumeID,
	})
	if err != nil {
		return err
	}
	defer infoClient.Close()

	// start a routine to watch the volume info
	volInfoCtr := ccontainer.NewCContainer[*volume.VolumeInfo](nil)
	errCh := make(chan error, 5)
	go func() {
		for {
			infoResp, err := infoClient.Recv()
			if err != nil {
				select {
				case errCh <- err:
				default:
				}
				return
			}
			volInfo := infoResp.GetVolumeInfo()
			if infoResp.GetNotFound() || volInfo.GetVolumeId() == "" {
				volInfo = nil
			}
			_ = volInfoCtr.SwapValue(func(oldInfo *volume.VolumeInfo) *volume.VolumeInfo {
				if oldInfo.EqualVT(volInfo) {
					// no change
					return oldInfo
				}
				return volInfo
			})
		}
	}()

	// Run one proxy volume controller at a time. stop ends the running one and
	// waits for it, so it never publishes itself over the next one.
	var running sync.WaitGroup
	stop := func() {}
	start := func(volInfo *volume.VolumeInfo) {
		proxyCtx, cancel := context.WithCancel(ctx)
		stop = func() { cancel(); running.Wait() }
		volumeIDAlias := t.c.cc.GetVolumeAliases()[volInfo.GetVolumeId()]
		running.Go(func() {
			err := t.execProxyVolumeController(proxyCtx, volInfo, volumeIDAlias.GetFrom(), volClient, success)
			if err != nil && proxyCtx.Err() == nil {
				select {
				case errCh <- err:
				default:
				}
			}
		})
	}
	defer func() { stop() }()

	// Restart the controller when the volume info changes. Without a volume
	// there is nothing to serve, so callers wait for the next one.
	var volInfo *volume.VolumeInfo
	for {
		volInfo, err = volInfoCtr.WaitValueChange(ctx, volInfo, errCh)
		stop()
		if err != nil {
			return err
		}
		if volInfo == nil {
			t.proxyVolCtr.SetValue(nil)
			continue
		}
		start(volInfo)
	}
}

// execProxyVolumeController executes the ProxyVolumeController.
func (t *proxyVolumeTracker) execProxyVolumeController(
	ctx context.Context,
	volumeInfo *volume.VolumeInfo,
	volumeIDAlias []string,
	volClient srpc.Client,
	success func(),
) error {
	// Construct the proxy volume controller with its remote storage services.
	proxyVolCtrl := NewProxyVolumeController(
		t.c.bus,
		t.le,
		volumeInfo,
		volumeIDAlias,
		volume_rpc.NewSRPCProxyVolumeClient(volClient),
		rpc_block.NewSRPCBlockStoreClient(volClient),
		rpc_bucket.NewSRPCBucketStoreClient(volClient),
		rpc_object.NewSRPCObjectStoreClient(volClient),
	)

	// Honor tracker cancellation before publishing the proxy volume controller.
	select {
	case <-ctx.Done():
		return context.Canceled
	default:
	}

	// Publish the ready proxy volume controller and execute it on the bus.
	t.le.Debug("proxy volume controller ready")
	t.proxyVolCtr.SetValue(proxyVolCtrl)
	success()
	return t.c.bus.ExecuteController(ctx, proxyVolCtrl)
}
