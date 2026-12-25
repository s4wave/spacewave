package plugin_entrypoint_controller

import (
	"context"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/ccontainer"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
)

// hostPluginScheduler is the host scheduler that runs this plugin, as seen
// through the PluginHost service.
type hostPluginScheduler struct {
	// srv is the plugin host service.
	srv bldr_plugin.SRPCPluginHostClient
	// instanceKey is the host scheduler's instance key.
	instanceKey string
	// statusCtr holds the latest snapshot received from the host.
	statusCtr *ccontainer.CContainer[*bldr_plugin.PluginStatusSnapshot]
}

// GetInstanceKey returns the host scheduler's instance key.
func (s *hostPluginScheduler) GetInstanceKey() string {
	return s.instanceKey
}

// PluginStatus returns the current plugin status snapshot.
func (s *hostPluginScheduler) PluginStatus() *bldr_plugin.PluginStatusSnapshot {
	return s.statusCtr.GetValue()
}

// AwaitPluginStatus waits for a snapshot accepted by valid.
func (s *hostPluginScheduler) AwaitPluginStatus(
	ctx context.Context,
	valid func(*bldr_plugin.PluginStatusSnapshot) (bool, error),
) (*bldr_plugin.PluginStatusSnapshot, error) {
	return s.statusCtr.WaitValueWithValidator(ctx, valid, nil)
}

// WaitPluginStatusChange waits until the scheduler's status differs from previous.
func (s *hostPluginScheduler) WaitPluginStatusChange(
	ctx context.Context,
	previous *bldr_plugin.PluginStatusSnapshot,
) (*bldr_plugin.PluginStatusSnapshot, error) {
	return s.statusCtr.WaitValueChange(ctx, previous, nil)
}

// RestartPlugin asks the host to restart the plugin loaded for instanceKey.
func (s *hostPluginScheduler) RestartPlugin(ctx context.Context, pluginID, instanceKey string) (bool, error) {
	resp, err := s.srv.RestartPlugin(ctx, &bldr_plugin.RestartPluginRequest{
		PluginId:    pluginID,
		InstanceKey: instanceKey,
	})
	return resp.GetLoaded(), err
}

// lookupPluginSchedulerResolver resolves LookupPluginScheduler with the host
// scheduler while the WatchPluginStatus stream stays open.
type lookupPluginSchedulerResolver struct {
	// c is the controller.
	c *Controller
}

// Resolve resolves the values, emitting them to the handler.
func (r *lookupPluginSchedulerResolver) Resolve(ctx context.Context, handler directive.ResolverHandler) error {
	// Open the plugin-status watch stream against the host scheduler.
	strm, err := r.c.srv.WatchPluginStatus(ctx, &bldr_plugin.WatchPluginStatusRequest{})
	if err != nil {
		return err
	}
	defer strm.Close()

	// Consume status snapshots, replacing the scheduler value once established.
	var scheduler *hostPluginScheduler
	var valID uint32
	for {
		msg, err := strm.Recv()
		if err != nil {
			if valID != 0 {
				_, _ = handler.RemoveValue(valID)
			}
			return err
		}

		status := msg.GetStatus()
		if status == nil {
			status = &bldr_plugin.PluginStatusSnapshot{}
		}
		if scheduler != nil {
			scheduler.statusCtr.SetValue(status)
			continue
		}

		// Publish the first snapshot as a new host plugin scheduler.
		scheduler = &hostPluginScheduler{
			srv:         r.c.srv,
			instanceKey: msg.GetInstanceKey(),
			statusCtr:   ccontainer.NewCContainer(status),
		}
		var accepted bool
		// Add the scheduler value and stop when the handler rejects the value.
		valID, accepted = handler.AddValue(bldr_plugin.LookupPluginSchedulerValue(scheduler))
		if !accepted {
			return nil
		}
		handler.MarkIdle(true)
	}
}

// _ is a type assertion
var (
	_ bldr_plugin.PluginScheduler = (*hostPluginScheduler)(nil)
	_ directive.Resolver          = (*lookupPluginSchedulerResolver)(nil)
)
