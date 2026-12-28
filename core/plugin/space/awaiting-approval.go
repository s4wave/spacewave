package plugin_space

import (
	"context"
	"slices"

	"github.com/aperturerobotics/util/broadcast"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
)

// WatchAwaitingApproval calls cb with the plugins among pluginIDs that have a
// build waiting for approval on this device, sorted by ID. It calls cb with the
// current list and again after each change, until ctx ends or the scheduler
// lookup fails.
//
// The list has two sources. The host scheduler reports a plugin when the Space
// asked it to load a build that needs approval. The Space reports a pinned
// plugin that has no approved build, because it asks the scheduler to load only
// the approved builds of a pinned plugin.
func (c *Controller) WatchAwaitingApproval(ctx context.Context, pluginIDs []string, cb func([]string)) error {
	// Watch the schedulers in the background and store their latest list in
	// held.
	ctx, cancel := context.WithCancel(ctx)
	var bcast broadcast.Broadcast
	var held []string
	var ready bool
	var watchErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		instanceKey := c.GetConfig().GetSpaceId()
		err := bldr_plugin.WatchPluginSchedulers(ctx, c.pluginBus(), func(
			_ []bldr_plugin.PluginScheduler,
			snapshots []*bldr_plugin.PluginStatusSnapshot,
		) error {
			ids := awaitingApproval(snapshots, instanceKey, pluginIDs)
			bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
				if !ready || !slices.Equal(ids, held) {
					held, ready = ids, true
					broadcast()
				}
			})
			return nil
		})
		bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			watchErr = err
			broadcast()
		})
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Combine that list with the Space's own and report each change.
	var shown []string
	first := true
	for {
		// Read both lists and the channels that close when they change.
		var ids []string
		var known bool
		var err error
		var heldCh <-chan struct{}
		bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			ids, known, err, heldCh = slices.Clone(held), ready, watchErr, getWaitCh()
		})
		if err != nil {
			return err
		}
		installs, installsCh := c.GetUnadmittedInstallsAndWaitCh()
		for _, id := range pluginIDs {
			if install := installs[id]; install != nil && !install.hasAdmitted {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		ids = slices.Compact(ids)

		// Call cb once the schedulers have reported, then only when the list
		// changes.
		if known && (first || !slices.Equal(ids, shown)) {
			first, shown = false, ids
			cb(ids)
		}

		// Wait for either list to change.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-heldCh:
		case <-installsCh:
		}
	}
}

// awaitingApproval returns the sorted plugins among pluginIDs with an
// execution for instanceKey awaiting approval in any of snapshots.
func awaitingApproval(snapshots []*bldr_plugin.PluginStatusSnapshot, instanceKey string, pluginIDs []string) []string {
	// Index the requested plugins.
	requested := make(map[string]struct{}, len(pluginIDs))
	for _, id := range pluginIDs {
		requested[id] = struct{}{}
	}

	// Collect the requested executions of this Space awaiting approval.
	var ids []string
	for _, snapshot := range snapshots {
		for _, exec := range snapshot.GetExecutions() {
			_, ok := requested[exec.GetPluginId()]
			if ok && exec.GetInstanceKey() == instanceKey &&
				exec.GetSwap().GetAwaitingApproval() != nil {
				ids = append(ids, exec.GetPluginId())
			}
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
