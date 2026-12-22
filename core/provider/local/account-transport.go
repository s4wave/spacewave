package provider_local

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	provider "github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/transport"
	transport_slot "github.com/s4wave/spacewave/core/transport/slot"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// signalingEndpoint is the server a transport signals its peers through. The
// zero value runs a transport without signaling.
type signalingEndpoint struct {
	// url is the server's URL.
	url string
	// signingEnvPrefix separates the signatures of each cloud environment.
	signingEnvPrefix string
}

// sessionTransportConfig is what a Session transport was started with.
type sessionTransportConfig struct {
	// peerID is the Session's peer.
	peerID peer.ID
	// signaling is the endpoint it signals through.
	signaling signalingEndpoint
}

// sessionTransportSlot holds the account's one Session transport.
type sessionTransportSlot = transport_slot.Slot[*transport.SessionTransport, sessionTransportConfig]

// initSessionTransport builds the account's empty transport slot.
func (a *ProviderAccount) initSessionTransport() {
	a.sessionTransport = transport_slot.New[*transport.SessionTransport, sessionTransportConfig](
		a.le,
		providerBackoff,
		a.wakeSessionWaiters,
	)
}

// ensureSessionTransport returns a ready transport for the Session with
// sessionPriv. policy says when it uses the transport that already runs. One it
// starts runs until owner ends.
func (a *ProviderAccount) ensureSessionTransport(
	ctx, owner context.Context,
	sessionPriv crypto.PrivKey,
	signaling signalingEndpoint,
	policy transport_slot.Policy,
) (*transport.SessionTransport, error) {
	// Identify the requested transport.
	peerID, err := peer.IDFromPrivateKey(sessionPriv)
	if err != nil {
		return nil, errors.Wrap(err, "derive session peer ID")
	}

	// Follow or start it.
	config := sessionTransportConfig{peerID: peerID, signaling: signaling}
	st, _, err := a.sessionTransport.Ensure(ctx, owner, config, policy, func() (*transport.SessionTransport, error) {
		return a.buildSessionTransport(sessionPriv, signaling)
	})
	return st, err
}

// buildSessionTransport builds a transport that admits this account's Sessions
// and the members of its Spaces.
func (a *ProviderAccount) buildSessionTransport(sessionPriv crypto.PrivKey, signaling signalingEndpoint) (*transport.SessionTransport, error) {
	// Authorize peers against the account's own state.
	options := slices.Clone(a.t.p.transportOptions)
	options = append(options,
		transport.WithStartupRetry(),
		transport.WithPeerAuthorizer(a.authorizeAccountSession),
		transport.WithPeerAuthorizationWatch(a.watchAccountSessions),
		transport.WithLinkAuthorizer(a.authorizeSpaceMember),
		transport.WithSpaceAuthorizer(a.authorizeSpaceReader),
		transport.WithSpaceWriterAuthorizer(a.authorizeSpaceWriter),
		transport.WithSpaceMemberWatch(a.watchSpaceMembers),
		transport.WithDEXRequestAuthorizer(a.authorizeDEXRequest),
		a.t.p.localNetwork,
	)

	// Find nearby Devices of the account's Spaces.
	if a.rendezvous != nil {
		options = append(options, transport.WithRendezvousSet(a.rendezvous.Set()))
	}
	return transport.NewSessionTransport(a.le, a.t.p.b, sessionPriv, signaling.url, signaling.signingEnvPrefix, options...)
}

// EnsureConfiguredSessionTransport follows the session mount's transport and
// uses the provider's trusted signaling endpoint only when it must create one.
// It never replaces a mounted transport with an RPC-owned transport.
func (a *ProviderAccount) EnsureConfiguredSessionTransport(ctx context.Context, sessionPriv crypto.PrivKey) error {
	_, err := a.ensureSessionTransport(ctx, a.transportOwner(ctx), sessionPriv, a.fallbackSignalingEndpoint(), transport_slot.PolicyFollow)
	return err
}

// transportOwner returns the account's lifecycle, which a transport outlives
// its caller on. An account built without one, as in a package test, uses ctx.
func (a *ProviderAccount) transportOwner(ctx context.Context) context.Context {
	if a.lifecycleCtx == nil {
		return ctx
	}
	return a.lifecycleCtx
}

// GetSessionTransport returns the running session transport, or nil.
func (a *ProviderAccount) GetSessionTransport() *transport.SessionTransport {
	return a.sessionTransport.Get()
}

// GetTransportSnapshotWithWait returns whether transport is running and its wait channel.
func (a *ProviderAccount) GetTransportSnapshotWithWait() (bool, <-chan struct{}) {
	st, wait := a.sessionTransport.GetWithWait()
	return st != nil, wait
}

// StopSessionTransport stops the running session transport if any.
func (a *ProviderAccount) StopSessionTransport() {
	if err := a.sessionTransport.Stop(context.Background()); err != nil {
		a.le.WithError(err).Warn("failed to stop session transport")
	}
}

// stopSessionPeerTransport ends network use of a locked Session credential
// without stopping an explicitly selected transport for another Session.
func (a *ProviderAccount) stopSessionPeerTransport(ctx context.Context, sessionPeer peer.ID) error {
	return a.sessionTransport.StopIf(ctx, func(conf sessionTransportConfig) bool { return conf.peerID == sessionPeer })
}

// wakeSessionWaiters wakes the provider's Session account waiters after this
// account's Session transport starts or stops. An account built without a
// tracker, as in a package test, has none.
func (a *ProviderAccount) wakeSessionWaiters() {
	if a.t != nil {
		a.t.p.wakeSessionWaiters()
	}
}

// fallbackSignalingEndpoint returns the configured trusted cloud signaling
// endpoint for sessions whose cloud relay lookup found nothing. Standalone
// local sessions have no linked cloud account, so the persisted provider
// signaling URL is their only rendezvous. An empty signaling URL keeps
// standalone local sessions without signaling.
func (a *ProviderAccount) fallbackSignalingEndpoint() signalingEndpoint {
	return signalingEndpoint{
		url:              a.t.p.signalingURL,
		signingEnvPrefix: a.t.p.signalingEnvPrefix,
	}
}

// lookupCloudRelayEndpoint resolves the cloud relay endpoint and signing
// environment via the configured Spacewave Cloud provider. Empty fields keep
// local accounts usable without cloud signaling.
func (a *ProviderAccount) lookupCloudRelayEndpoint(ctx context.Context) signalingEndpoint {
	// Look up the Spacewave provider and require its relay endpoint.
	type relayProvider interface {
		GetEndpoint() string
		GetSigningEnvPrefix() string
	}
	swProv, swProvRef, err := provider.ExLookupProvider(ctx, a.t.p.b, "spacewave", true, nil)
	if err != nil || swProv == nil {
		a.le.Debug("no spacewave provider found, transport will run without signaling")
		return signalingEndpoint{}
	}
	defer swProvRef.Release()
	rp, ok := swProv.(relayProvider)
	if !ok {
		a.le.Warn("spacewave provider does not expose relay endpoint")
		return signalingEndpoint{}
	}

	// Log the resolved cloud relay endpoint.
	relay := signalingEndpoint{
		url:              rp.GetEndpoint(),
		signingEnvPrefix: rp.GetSigningEnvPrefix(),
	}
	a.le.WithField("signaling-url", relay.url).WithField("signing-env-prefix", relay.signingEnvPrefix).Debug("resolved cloud signaling endpoint")
	return relay
}

// GetOnlinePeerIDsWithWait returns the base58 peer IDs of paired devices that
// have an active bifrost link and change channels for transport and
// link state.
func (a *ProviderAccount) GetOnlinePeerIDsWithWait(peerIDs []string) ([]string, []<-chan struct{}) {
	// Return no peers when the session transport is not running.
	_, transportCh := a.GetTransportSnapshotWithWait()
	st := a.GetSessionTransport()
	if st == nil {
		return nil, []<-chan struct{}{transportCh}
	}

	// Decode the requested peers and return those with a live link.
	decoded := make([]peer.ID, 0, len(peerIDs))
	peerIDStrings := make(map[peer.ID]string, len(peerIDs))
	for _, pidStr := range peerIDs {
		remotePeerID, err := peer.IDB58Decode(pidStr)
		if err != nil {
			continue
		}
		decoded = append(decoded, remotePeerID)
		peerIDStrings[remotePeerID] = pidStr
	}
	linked, linkChs := st.GetLinkedPeerIDsSnapshotWithWait(decoded)
	online := make([]string, 0, len(linked))
	for _, peerID := range decoded {
		if _, ok := linked[peerID]; ok {
			online = append(online, peerIDStrings[peerID])
		}
	}
	return online, append(linkChs, transportCh)
}
