package os_sources

import (
	"maps"
	"slices"

	"github.com/pkg/errors"
)

// Registry stores and dispatches registered system source providers.
type Registry struct {
	// providers maps ProviderKind to its concrete Provider implementation.
	providers map[ProviderKind]Provider
}

// NewRegistry builds a Registry from the provided Provider implementations.
func NewRegistry(providers ...Provider) (*Registry, error) {
	// Reject duplicate or invalid provider registrations.
	r := &Registry{providers: make(map[ProviderKind]Provider, len(providers))}
	for _, p := range providers {
		if p == nil || !p.Kind().Valid() {
			return nil, errors.Wrap(ErrInvalidPin, "cannot register nil or invalid provider")
		}
		if _, dup := r.providers[p.Kind()]; dup {
			return nil, errors.Wrapf(ErrDuplicateOwner, "provider %s already registered", p.Kind())
		}
		r.providers[p.Kind()] = p
	}
	return r, nil
}

// Get returns the registered Provider for kind, failing closed if absent.
func (r *Registry) Get(kind ProviderKind) (Provider, error) {
	p, ok := r.providers[kind]
	if !ok {
		return nil, errors.Wrapf(ErrInvalidPin, "provider %q is not registered", kind)
	}
	return p, nil
}

// Kinds returns all registered ProviderKind identifiers in sorted order.
func (r *Registry) Kinds() []ProviderKind {
	return slices.Sorted(maps.Keys(r.providers))
}
