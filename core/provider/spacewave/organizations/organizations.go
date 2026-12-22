// Package organizations holds the organizations a cloud account belongs to.
package organizations

import (
	"context"
	"slices"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/snapshotcache"
	"github.com/sirupsen/logrus"
)

// Organizations is the account's organization list, the details of each, and the
// work that follows a change to one.
//
// The list is loaded once something needs it kept and is then replaced whole, so
// a list handed to a watcher never changes. Every change to the list or to a
// snapshot wakes the watchers.
type Organizations struct {
	// le is the logger.
	le *logrus.Entry
	// client returns the client to read with.
	client func() (Client, error)
	// snapshots caches the details of each organization.
	snapshots *snapshotcache.Store[Snapshot]
	// syncs runs Options.Sync, one run at a time for each organization.
	syncs *keyed.Keyed[string, struct{}]
	// reload refetches a loaded list and drops the snapshots.
	reload *routine.RoutineContainer

	// bcast fires when the list or a snapshot changes, and guards the fields below.
	bcast broadcast.Broadcast
	// list is the last organization list. Replace it; never change it in place.
	list []*api.OrgResponse
	// loaded reports that list was fetched at least once.
	loaded bool
}

// New builds the organizations of one account. Its work runs once SetContext is
// called.
func New(le *logrus.Entry, opts Options) *Organizations {
	// Build the snapshot cache, the keyed syncs and the reload.
	o := &Organizations{le: le, client: opts.Client}
	o.snapshots = snapshotcache.NewStore(opts.SnapshotOptions, o.fetchSnapshot)
	o.syncs = keyed.NewKeyedWithLogger(
		func(orgID string) (keyed.Routine, struct{}) {
			return func(ctx context.Context) error { return opts.Sync(ctx, orgID) }, struct{}{}
		},
		le.WithField("subsystem", "org-sync"),
		keyed.WithRetry[string, struct{}](opts.SyncBackoff),
	)
	o.reload = routine.NewRoutineContainerWithLogger(le.WithField("routine", "org-reload"))
	return o
}

// SetContext runs queued work on ctx.
func (o *Organizations) SetContext(ctx context.Context) {
	o.syncs.SetContext(ctx, true)
	o.reload.SetContext(ctx, true)
}

// ClearContext stops the work.
func (o *Organizations) ClearContext() {
	o.syncs.ClearContext()
	o.reload.ClearContext()
}

// List returns the loaded list, or reads the cloud when none is loaded. It does
// not keep what it read; Refresh and Watch load the list.
func (o *Organizations) List(ctx context.Context) ([]*api.OrgResponse, error) {
	if list, loaded := o.loadedList(); loaded {
		return slices.Clone(list), nil
	}
	return o.fetchList(ctx)
}

// Get returns a copy of the organization in the loaded list, or nil.
func (o *Organizations) Get(orgID string) *api.OrgResponse {
	list, _ := o.loadedList()
	for _, org := range list {
		if orgID != "" && org.GetId() == orgID {
			return org.CloneVT()
		}
	}
	return nil
}

// Owned returns the IDs of the organizations in the loaded list that this
// account owns.
func (o *Organizations) Owned() []string {
	var ids []string
	list, _ := o.loadedList()
	for _, org := range list {
		if IsOwnerRole(org.GetRole()) {
			ids = append(ids, org.GetId())
		}
	}
	return ids
}

// OwnerOf returns the organization in the loaded list that owns a SharedObject.
func (o *Organizations) OwnerOf(soID string) (string, bool) {
	list, _ := o.loadedList()
	for _, org := range list {
		if soID != "" && slices.Contains(org.GetSpaceIds(), soID) {
			return org.GetId(), true
		}
	}
	return "", false
}

// Watch calls cb with the list now and after each change until ctx ends. It
// loads the list when none is loaded.
func (o *Organizations) Watch(ctx context.Context, cb func([]*api.OrgResponse)) error {
	// Load the list off this path, so a slow cloud does not hold the watch.
	if _, loaded := o.loadedList(); !loaded {
		go o.refreshOrWarn(ctx)
	}

	for {
		// Take the wait channel with the list, so no change falls between them.
		var ch <-chan struct{}
		var list []*api.OrgResponse
		var loaded bool
		o.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			ch, list, loaded = getWaitCh(), o.list, o.loaded
		})
		if loaded {
			cb(list)
		}

		// Wait for the next change.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

// Changed returns a channel that closes at the next change to the list or to a
// snapshot. Take it before reading, so a change during the read is not missed.
func (o *Organizations) Changed() <-chan struct{} {
	var ch <-chan struct{}
	o.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		ch = getWaitCh()
	})
	return ch
}

// Refresh loads the list from the cloud and drops every snapshot.
func (o *Organizations) Refresh(ctx context.Context) error {
	list, err := o.fetchList(ctx)
	if err != nil {
		return err
	}
	o.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		o.list, o.loaded = list, true
		o.snapshots.InvalidateAll()
		broadcast()
	})
	return nil
}

// Reload drops every snapshot and refetches a loaded list in the background. The
// cloud's change events are lost while the Session websocket is down, so each
// connect calls it. A list never loaded is fetched by its first reader instead.
func (o *Organizations) Reload() {
	// Install the routine on first use, so starting the work does not fetch.
	// Replacing a run in progress is right: it may have read an older list.
	o.reload.SetRoutine(func(ctx context.Context) error {
		o.reloadNow(ctx)
		return nil
	})
}

// reloadNow is one Reload.
func (o *Organizations) reloadNow(ctx context.Context) {
	var loaded bool
	o.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		loaded = o.loaded
		o.snapshots.InvalidateAll()
		broadcast()
	})
	if loaded {
		o.refreshOrWarn(ctx)
	}
}

// PublishCreated adds the organization the cloud just created to a loaded list,
// without reading the cloud again.
func (o *Organizations) PublishCreated(org *api.OrgResponse) {
	if org.GetId() == "" {
		return
	}
	created := org.CloneVT()
	o.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Replace the entry in a copy, since watchers hold the current list.
		if o.loaded {
			list := slices.Clone(o.list)
			at := slices.IndexFunc(list, func(org *api.OrgResponse) bool { return org.GetId() == created.GetId() })
			if at >= 0 {
				list[at] = created
			} else {
				list = append(list, created)
			}
			o.list = list
		}
		o.snapshots.Invalidate(created.GetId())
		broadcast()
	})
}

// QueueSync syncs one organization in the background. A run already in progress
// may have read the organization before this change, so it is canceled and
// replaced rather than left to finish.
func (o *Organizations) QueueSync(orgID string) {
	if orgID == "" {
		return
	}
	if existed, _ := o.syncs.RestartRoutine(orgID); !existed {
		o.syncs.SetKey(orgID, true)
	}
}

// loadedList returns the list and whether one is loaded.
func (o *Organizations) loadedList() ([]*api.OrgResponse, bool) {
	var list []*api.OrgResponse
	var loaded bool
	o.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		list, loaded = o.list, o.loaded
	})
	return list, loaded
}

// refreshOrWarn refreshes the list where no caller can take the error.
func (o *Organizations) refreshOrWarn(ctx context.Context) {
	if err := o.Refresh(ctx); err != nil && ctx.Err() == nil {
		o.le.WithError(err).Warn("failed to fetch org list")
	}
}

// fetchList reads the list from the cloud.
func (o *Organizations) fetchList(ctx context.Context) ([]*api.OrgResponse, error) {
	// Read the list with the current client.
	cli, err := o.client()
	if err != nil {
		return nil, err
	}
	data, err := cli.ListOrganizations(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "list organizations")
	}

	// Decode it.
	resp := &api.ListOrgsResponse{}
	if err := resp.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal organization list")
	}
	return resp.GetOrganizations(), nil
}

// IsOwnerRole reports whether an organization role is the owner's.
func IsOwnerRole(roleID string) bool {
	return roleID == "owner" || roleID == "org:owner"
}
