package desktop_tray

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/s4wave/spacewave/resource"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

type desktopTrayRegistration struct {
	resourceID               uint32
	entry                    *DesktopTrayEntry
	attachedActionResourceID uint32
	client                   resource_server.ResourceClientContext
}

// DesktopTray is an in-memory resource-backed desktop tray registry.
type DesktopTray struct {
	mux srpc.Invoker

	bcast         broadcast.Broadcast
	registrations map[uint32]*desktopTrayRegistration
	// byEntryID indexes active registrations by entry ID under bcast for O(1)
	// duplicate checks and action lookup.
	byEntryID map[string]uint32
}

// NewDesktopTray creates a new DesktopTray.
func NewDesktopTray() *DesktopTray {
	// Construct the tray and register its RPC service on a new mux.
	r := &DesktopTray{
		registrations: make(map[uint32]*desktopTrayRegistration),
		byEntryID:     make(map[string]uint32),
	}
	mux := srpc.NewMux()
	_ = SRPCRegisterDesktopTrayResourceService(mux, r)
	r.mux = mux
	return r
}

// GetMux returns the rpc mux.
func (r *DesktopTray) GetMux() srpc.Invoker {
	return r.mux
}

// RegisterDesktopTrayEntry registers one resource-backed tray entry.
func (r *DesktopTray) RegisterDesktopTrayEntry(
	ctx context.Context,
	req *RegisterDesktopTrayEntryRequest,
) (*RegisterDesktopTrayEntryResponse, error) {
	// Validate the entry reference and its identifier.
	entry := req.GetEntry()
	if entry == nil {
		return nil, ErrDesktopTrayEntryRequired
	}
	if entry.GetId() == "" {
		return nil, ErrDesktopTrayEntryIdRequired
	}

	// Resolve the registering resource client context.
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Reject an entry id that is already registered.
	var duplicate bool
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		duplicate = r.hasEntryIDLocked(entry.GetId(), 0)
	})
	if duplicate {
		return nil, ErrDesktopTrayEntryDuplicate
	}

	// Construct the entry resource and its registration record.
	entryResource := NewDesktopTrayEntryResource(r)
	reg := &desktopTrayRegistration{
		entry:                    entry.CloneVT(),
		attachedActionResourceID: req.GetAttachedActionResourceId(),
		client:                   client,
	}

	// Publish the entry resource and release its registration on release.
	var released bool
	var resourceID uint32
	resourceID, err = client.AddResourceValue(entryResource.GetMux(), entryResource, func() {
		r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			// Remove the registration and its entry-ID index on resource release.
			released = true
			existing, ok := r.registrations[resourceID]
			if !ok {
				return
			}
			delete(r.registrations, resourceID)
			if existing != nil && existing.entry != nil {
				if ownerID, indexed := r.byEntryID[existing.entry.GetId()]; indexed && ownerID == resourceID {
					delete(r.byEntryID, existing.entry.GetId())
				}
			}
			broadcast()
		})
	})
	if err != nil {
		return nil, err
	}

	// Record the resource on the entry and register it unless it raced.
	entryResource.SetResourceID(resourceID)
	reg.resourceID = resourceID
	var releasedBeforeRegistration bool
	duplicate = false
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Store the registration unless release or a duplicate ID raced ahead.
		if released {
			releasedBeforeRegistration = true
			return
		}
		if r.hasEntryIDLocked(entry.GetId(), 0) {
			duplicate = true
			return
		}
		r.registrations[resourceID] = reg
		r.byEntryID[reg.entry.GetId()] = resourceID
		broadcast()
	})
	if duplicate {
		client.ReleaseResource(resourceID)
		return nil, ErrDesktopTrayEntryDuplicate
	}
	if releasedBeforeRegistration {
		return nil, resource.ErrClientReleased
	}

	return &RegisterDesktopTrayEntryResponse{
		ResourceId: resourceID,
	}, nil
}

// WatchDesktopTray streams the full ordered tray tree.
func (r *DesktopTray) WatchDesktopTray(
	req *WatchDesktopTrayRequest,
	strm SRPCDesktopTrayResourceService_WatchDesktopTrayStream,
) error {
	ctx := strm.Context()

	// Snapshot the tray state under the lock and wait for the next change.
	for {
		var state *DesktopTrayState
		var waitCh <-chan struct{}

		r.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			state = r.snapshotLocked()
			waitCh = getWaitCh()
		})

		// Send the snapshot outside the lock and wait for change or cancel.
		if err := strm.Send(&WatchDesktopTrayResponse{
			State: state,
		}); err != nil {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}

// InvokeDesktopTrayEntry invokes an action entry by id.
func (r *DesktopTray) InvokeDesktopTrayEntry(
	ctx context.Context,
	req *InvokeDesktopTrayEntryRequest,
) (*InvokeDesktopTrayEntryResponse, error) {
	// Validate the requested entry identifier.
	entryID := req.GetEntryId()
	if entryID == "" {
		return nil, ErrDesktopTrayEntryIdRequired
	}

	// Snapshot the registration and clone its entry under bcast so concurrent
	// setEntry/setActive/setEnabled calls cannot race on reg.entry.
	var entry *DesktopTrayEntry
	var attachedActionResourceID uint32
	var client resource_server.ResourceClientContext
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Look up the registration by entry ID and copy its fields under lock.
		resourceID, ok := r.byEntryID[entryID]
		if !ok {
			return
		}
		candidate := r.registrations[resourceID]
		if candidate == nil || candidate.entry == nil {
			return
		}
		entry = candidate.entry.CloneVT()
		attachedActionResourceID = candidate.attachedActionResourceID
		client = candidate.client
	})
	if entry == nil {
		return nil, ErrDesktopTrayEntryNotFound
	}

	// Reject an entry that is not an enabled attached-handler action.
	if entry.GetKind() != DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_ACTION || !entry.GetEnabled() {
		return nil, ErrDesktopTrayEntryNotInvokable
	}
	action := entry.GetAction()
	if action == nil || action.GetKind() != DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_ATTACHED_HANDLER {
		return nil, ErrDesktopTrayEntryNotInvokable
	}
	if attachedActionResourceID == 0 {
		return nil, ErrDesktopTrayActionHandlerRequired
	}

	// Forward the action to the attached handler resource.
	attachedClient, err := client.GetAttachedResource(attachedActionResourceID)
	if err != nil {
		return nil, err
	}
	handler := NewSRPCDesktopTrayActionHandlerServiceClient(attachedClient)
	_, err = handler.HandleDesktopTrayAction(ctx, &HandleDesktopTrayActionRequest{
		EntryId: entry.GetId(),
		Action:  action,
	})
	if err != nil {
		return nil, err
	}

	return &InvokeDesktopTrayEntryResponse{}, nil
}

func (r *DesktopTray) setEntry(resourceID uint32, entry *DesktopTrayEntry) error {
	// Replace the registration's entry and reject duplicate ids.
	var found bool
	var duplicate bool
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Replace the entry only when the registration still exists.
		reg := r.registrations[resourceID]
		if reg == nil {
			return
		}
		if r.hasEntryIDLocked(entry.GetId(), resourceID) {
			duplicate = true
			return
		}
		if reg.entry != nil && reg.entry.GetId() != entry.GetId() {
			if ownerID, ok := r.byEntryID[reg.entry.GetId()]; ok && ownerID == resourceID {
				delete(r.byEntryID, reg.entry.GetId())
			}
		}
		reg.entry = entry.CloneVT()
		r.byEntryID[reg.entry.GetId()] = resourceID
		found = true
		broadcast()
	})
	if duplicate {
		return ErrDesktopTrayEntryDuplicate
	}
	if !found {
		return ErrDesktopTrayEntryNotFound
	}
	return nil
}

func (r *DesktopTray) setActive(resourceID uint32, active bool) error {
	// Set the registration's active flag and broadcast a change.
	var found bool
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Update the flag only when the registration still exists.
		reg := r.registrations[resourceID]
		if reg == nil {
			return
		}
		if reg.entry.GetActive() == active {
			found = true
			return
		}
		reg.entry.Active = active
		found = true
		broadcast()
	})
	if !found {
		return ErrDesktopTrayEntryNotFound
	}
	return nil
}

func (r *DesktopTray) setEnabled(resourceID uint32, enabled bool) error {
	// Set the registration's enabled flag and broadcast a change.
	var found bool
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Update the flag only when the registration still exists.
		reg := r.registrations[resourceID]
		if reg == nil {
			return
		}
		if reg.entry.GetEnabled() == enabled {
			found = true
			return
		}
		reg.entry.Enabled = enabled
		found = true
		broadcast()
	})
	if !found {
		return ErrDesktopTrayEntryNotFound
	}
	return nil
}

func (r *DesktopTray) snapshotLocked() *DesktopTrayState {
	// Collect the valid registrations in deterministic order.
	regs := make([]*desktopTrayRegistration, 0, len(r.registrations))
	for _, reg := range r.registrations {
		if reg == nil || reg.entry == nil {
			continue
		}
		regs = append(regs, reg)
	}

	// Order entries by path segments, group, order, id, then resource id.
	slices.SortFunc(regs, func(a, b *desktopTrayRegistration) int {
		// Compare path segments, then break ties by group, order, id, and resource id.
		left := a.entry
		right := b.entry
		if c := slices.Compare(left.GetPath(), right.GetPath()); c != 0 {
			return c
		}
		if c := cmp.Compare(left.GetGroup(), right.GetGroup()); c != 0 {
			return c
		}
		if c := cmp.Compare(left.GetOrder(), right.GetOrder()); c != 0 {
			return c
		}
		if c := cmp.Compare(left.GetId(), right.GetId()); c != 0 {
			return c
		}
		return cmp.Compare(a.resourceID, b.resourceID)
	})

	// Clone the entries and fold them into the tray icon state.
	entries := make([]*DesktopTrayEntry, 0, len(regs))
	iconState := DesktopTrayIconState_DESKTOP_TRAY_ICON_STATE_NORMAL
	var statusText string
	for _, reg := range regs {
		entry := reg.entry.CloneVT()
		entries = append(entries, entry)
		if entry.GetIconState() > iconState {
			iconState = entry.GetIconState()
		}
		if statusText == "" && entry.GetId() == "title" {
			statusText = desktopTrayTitleStatusText(entry.GetLabel())
		}
	}
	return &DesktopTrayState{
		Entries:    entries,
		IconState:  iconState,
		StatusText: statusText,
	}
}

func desktopTrayTitleStatusText(label string) string {
	return strings.TrimPrefix(label, "Spacewave: ")
}

func (r *DesktopTray) hasEntryIDLocked(entryID string, exceptResourceID uint32) bool {
	// Report whether another registration already uses the entry id in O(1).
	ownerID, ok := r.byEntryID[entryID]
	return ok && ownerID != exceptResourceID
}

// _ is a type assertion
var _ SRPCDesktopTrayResourceServiceServer = (*DesktopTray)(nil)
