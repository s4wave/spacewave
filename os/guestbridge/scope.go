package guestbridge

import (
	"context"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

var (
	// ErrSpaceScopeDenied is returned when a GuestBridge Space RPC targets a
	// Space outside the sandbox's single designated throwaway Space or invokes
	// a disallowed service.
	ErrSpaceScopeDenied = errors.New("guestbridge: space RPC denied by single-space scope")
)

// SpaceRPCHandler executes one already-authorized Space RPC on the host side
// without ever exposing host account keys to the guest.
type SpaceRPCHandler func(ctx context.Context, serviceID, methodID string, payload []byte) ([]byte, error)

// SpaceScope enforces that a GuestBridge forwards Space RPCs to at most one
// designated Space (NETWORK_MODE_SPACE_ONLY) and an optional service allowlist.
type SpaceScope struct {
	// allowedSpaceID is the sole Space ID the guest may access.
	allowedSpaceID string
	// allowedServices optionally restricts which starpc service IDs may be called.
	allowedServices []string
	// handler executes authorized Space RPCs on behalf of the guest.
	handler SpaceRPCHandler
}

// NewSpaceScope constructs a single-Space RPC scope for allowedSpaceID.
func NewSpaceScope(allowedSpaceID string, allowedServices []string, handler SpaceRPCHandler) *SpaceScope {
	return &SpaceScope{
		allowedSpaceID:  strings.TrimSpace(allowedSpaceID),
		allowedServices: slices.Clone(allowedServices),
		handler:         handler,
	}
}

// AllowedSpaceID returns the sole Space ID permitted by this scope.
func (s *SpaceScope) AllowedSpaceID() string {
	if s == nil {
		return ""
	}
	return s.allowedSpaceID
}

// Forward validates that req targets the single allowed Space and service, then
// delegates execution to the host-side handler without exposing host keys.
func (s *SpaceScope) Forward(ctx context.Context, req *SpaceRPCRequest) (*SpaceRPCResponse, error) {
	// Require a configured single-Space scope and handler.
	if s == nil || s.allowedSpaceID == "" || s.handler == nil {
		return nil, errors.Wrap(ErrSpaceScopeDenied, "no scoped space configured")
	}
	if req == nil {
		return nil, errors.Wrap(ErrSpaceScopeDenied, "request is required")
	}

	// Reject any request targeting another Space or an empty service/method.
	spaceID := strings.TrimSpace(req.GetSpaceId())
	if spaceID == "" || spaceID != s.allowedSpaceID {
		return nil, errors.Wrapf(ErrSpaceScopeDenied, "space %q is outside allowed scope %q", spaceID, s.allowedSpaceID)
	}
	serviceID := strings.TrimSpace(req.GetServiceId())
	methodID := strings.TrimSpace(req.GetMethodId())
	if serviceID == "" || methodID == "" {
		return nil, errors.Wrap(ErrSpaceScopeDenied, "service_id and method_id are required")
	}
	if len(s.allowedServices) > 0 && !slices.Contains(s.allowedServices, serviceID) {
		return nil, errors.Wrapf(ErrSpaceScopeDenied, "service %q is not in allowed services", serviceID)
	}

	// Execute the scoped RPC on the host handler and return the binary payload.
	respBytes, err := s.handler(ctx, serviceID, methodID, req.GetPayload())
	if err != nil {
		return &SpaceRPCResponse{
			ErrorMessage: err.Error(),
		}, nil
	}
	return &SpaceRPCResponse{
		Payload: respBytes,
	}, nil
}
