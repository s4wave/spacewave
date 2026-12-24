package plugin_space_runtime

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/sirupsen/logrus"
)

// ObservePluginStatus reads the status of the Space's plugins and waits for
// that exact snapshot to change. The snapshot is empty until the scheduler that
// runs the plugins has reported.
func (g *Generation) ObservePluginStatus() (*bldr_plugin.PluginStatusSnapshot, func(context.Context) error) {
	snapshot := g.pluginStatus.GetValue()
	return snapshot, func(ctx context.Context) error {
		_, err := g.pluginStatus.WaitValueChange(ctx, snapshot, nil)
		return err
	}
}

// followPluginStatus publishes the status rows of the Space's plugins until ctx
// ends. b is the bus that receives the Space's plugin loads. When the Space
// runs inside a plugin, the parent's scheduler runs its plugins, so the
// generation's own scheduler has no rows for them.
//
// Each status change of a scheduler reachable from b costs one pass over that
// scheduler's rows. Observers wake only when a row of this Space changed.
func (g *Generation) followPluginStatus(ctx context.Context, le *logrus.Entry, b bus.Bus, instanceKey string) {
	err := bldr_plugin.WatchPluginSchedulers(ctx, b, func(
		_ []bldr_plugin.PluginScheduler,
		snapshots []*bldr_plugin.PluginStatusSnapshot,
	) error {
		g.pluginStatus.SetValue(pluginStatusOf(snapshots, instanceKey))
		return nil
	})
	if err != nil && ctx.Err() == nil {
		le.WithError(err).Warn("stopped following the status of the space plugins")
	}
}

// pluginStatusOf collects the rows of instanceKey from snapshots.
// The result shares the rows, which must not be mutated.
func pluginStatusOf(snapshots []*bldr_plugin.PluginStatusSnapshot, instanceKey string) *bldr_plugin.PluginStatusSnapshot {
	out := &bldr_plugin.PluginStatusSnapshot{}
	for _, snapshot := range snapshots {
		out.Plugins = appendInstanceRows(out.Plugins, snapshot.GetPlugins(), instanceKey)
		out.ManifestRecovery = appendInstanceRows(out.ManifestRecovery, snapshot.GetManifestRecovery(), instanceKey)
		out.Executions = appendInstanceRows(out.Executions, snapshot.GetExecutions(), instanceKey)
	}
	return out
}

// appendInstanceRows appends the rows of instanceKey to out.
func appendInstanceRows[T interface{ GetInstanceKey() string }](out, rows []T, instanceKey string) []T {
	for _, row := range rows {
		if row.GetInstanceKey() == instanceKey {
			out = append(out, row)
		}
	}
	return out
}
