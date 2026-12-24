package resource_session

import (
	"context"

	"github.com/pkg/errors"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// errKeepLinkedCopiesUnsupported is returned when a provider account keeps no
// account replica copies on this Device.
var errKeepLinkedCopiesUnsupported = errors.New("keeping a full copy is not supported by this provider account")

// linkedCopiesProvider is a provider account that stores this Device's
// keep-full-copy setting for its account replica copies.
type linkedCopiesProvider interface {
	// SetKeepLinkedCopies stores the setting, wakes the replica copies and
	// returns the setting's revision after the change.
	SetKeepLinkedCopies(ctx context.Context, keep bool) (uint64, error)
	// WatchKeepLinkedCopies calls emit with the setting and the revision it
	// reflects, then after each write.
	WatchKeepLinkedCopies(ctx context.Context, emit func(keep bool, revision uint64) error) error
}

// _ is a type assertion: the local provider account stores the setting.
var _ linkedCopiesProvider = (*provider_local.ProviderAccount)(nil)

// linkedCopiesProvider returns the provider account's keep-full-copy setting.
func (r *SessionResource) linkedCopiesProvider() (linkedCopiesProvider, error) {
	prov, ok := r.session.GetProviderAccount().(linkedCopiesProvider)
	if !ok || prov == nil {
		return nil, errKeepLinkedCopiesUnsupported
	}
	return prov, nil
}

// SetKeepLinkedCopies stores whether this Device keeps a full copy of the
// account's Spaces.
func (r *SessionResource) SetKeepLinkedCopies(
	ctx context.Context,
	req *s4wave_session.SetKeepLinkedCopiesRequest,
) (*s4wave_session.SetKeepLinkedCopiesResponse, error) {
	// Resolve the provider account's setting.
	prov, err := r.linkedCopiesProvider()
	if err != nil {
		return nil, err
	}

	// Store the setting.
	revision, err := prov.SetKeepLinkedCopies(ctx, req.GetKeep())
	if err != nil {
		return nil, err
	}
	return &s4wave_session.SetKeepLinkedCopiesResponse{Revision: revision}, nil
}

// WatchKeepLinkedCopies streams this Device's keep-full-copy setting.
func (r *SessionResource) WatchKeepLinkedCopies(
	_ *s4wave_session.WatchKeepLinkedCopiesRequest,
	strm s4wave_session.SRPCSessionResourceService_WatchKeepLinkedCopiesStream,
) error {
	// Resolve the provider account's setting.
	prov, err := r.linkedCopiesProvider()
	if err != nil {
		return err
	}

	// Stream each changed setting.
	return prov.WatchKeepLinkedCopies(strm.Context(), func(keep bool, revision uint64) error {
		return strm.Send(&s4wave_session.WatchKeepLinkedCopiesResponse{Keep: keep, Revision: revision})
	})
}
