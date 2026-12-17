package resource_session

import (
	"context"

	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
)

// pinnedCallerSpace returns the Space SharedObjectRef a stamped non-host plugin
// caller is pinned to, and whether pinning applies to ctx.
func (r *SessionResource) pinnedCallerSpace(ctx context.Context) (*sobject.SharedObjectRef, bool) {
	// Skip pinning for native, host-set, and session-gateway approved callers.
	caller := bldr_plugin.PluginCallerFromContext(ctx)
	if caller == nil || caller.GetHostSet() || bldr_plugin.SessionGatewayApprovedFromContext(ctx) {
		return nil, false
	}

	// Parse the caller's Space binding key.
	ref, ok := space.SharedObjectRefFromEngineId(caller.GetBindingKey())
	if !ok {
		return nil, true
	}
	return ref, true
}

// checkPinnedSpaceID refuses a pinned non-host caller accessing any Space other
// than the Space (and provider account) its binding names.
func (r *SessionResource) checkPinnedSpaceID(ctx context.Context, sharedObjectID string) error {
	// Allow unpinned callers without restriction.
	pinnedRef, pinned := r.pinnedCallerSpace(ctx)
	if !pinned {
		return nil
	}

	// Require the requested Space and Session account to match the caller's binding.
	caller := bldr_plugin.PluginCallerFromContext(ctx)
	pinnedProv := pinnedRef.GetProviderResourceRef()
	sessProv := r.session.GetSessionRef().GetProviderResourceRef()
	if pinnedProv == nil || sessProv == nil ||
		pinnedProv.GetId() != sharedObjectID ||
		pinnedProv.GetProviderId() != sessProv.GetProviderId() ||
		pinnedProv.GetProviderAccountId() != sessProv.GetProviderAccountId() {
		return errors.Errorf("plugin %q is not bound to Space %q", caller.GetPluginId(), sharedObjectID)
	}
	return nil
}

// filterPinnedSpaces narrows list to the caller's own bound Space when ctx
// carries a pinned non-host plugin caller.
func (r *SessionResource) filterPinnedSpaces(ctx context.Context, list []*space.SpaceSoListEntry) []*space.SpaceSoListEntry {
	// Return the full list for unpinned callers.
	pinnedRef, pinned := r.pinnedCallerSpace(ctx)
	if !pinned {
		return list
	}

	// Retain only the entry matching the caller's bound Space and account.
	pinnedProv := pinnedRef.GetProviderResourceRef()
	sessProv := r.session.GetSessionRef().GetProviderResourceRef()
	if pinnedProv == nil || sessProv == nil ||
		pinnedProv.GetProviderId() != sessProv.GetProviderId() ||
		pinnedProv.GetProviderAccountId() != sessProv.GetProviderAccountId() {
		return nil
	}
	out := make([]*space.SpaceSoListEntry, 0, 1)
	for _, ent := range list {
		if ent.GetEntry().GetRef().GetProviderResourceRef().GetId() == pinnedProv.GetId() {
			out = append(out, ent)
		}
	}
	return out
}
