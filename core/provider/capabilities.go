package provider

import (
	"context"

	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/net/crypto"
)

// CapabilitiesProvider reports the hosted and provider-scoped features
// supported by a ProviderAccount.
type CapabilitiesProvider interface {
	GetProviderCapabilities() *ProviderCapabilities
}

// SessionInfoProvider supplies provider-specific identity metadata for
// GetSessionInfo without concrete provider switches.
type SessionInfoProvider interface {
	// PopulateSessionInfo returns the optional verified username and optional
	// override signing peer ID for a session of this account.
	PopulateSessionInfo(ctx context.Context) (username, signingPeerID string, err error)
}

// SpaceLeaveProvider relinquishes native participation in a Space without
// deleting retained local data.
type SpaceLeaveProvider interface {
	LeaveSpace(ctx context.Context, sessionKey crypto.PrivKey, soID, successorPeerID string) error
}

// SpaceRenameProvider updates the display name metadata for a Space.
type SpaceRenameProvider interface {
	RenameSharedObject(ctx context.Context, soID, displayName string, encodedMeta []byte) error
}

// JoinRequestResolver grants or refuses a pending Space join request.
type JoinRequestResolver interface {
	ResolveJoinRequest(ctx context.Context, spaceID, peerID string, grant bool) error
}

// AccountSessionStoreProvider exposes the local volume and session object
// store ID for an account's sessions.
type AccountSessionStoreProvider interface {
	GetVolume() volume.Volume
	AccountSessionObjectStoreID() string
}

// DirectP2PPolicyProvider persists and reads a Session's direct-P2P policy.
type DirectP2PPolicyProvider interface {
	GetDirectP2PEnabled() bool
	SetDirectP2PEnabled(ctx context.Context, enabled bool) error
}
