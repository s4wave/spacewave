package provider_spacewave

import (
	"context"
	"net/http"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	sharedobject_dexaccess "github.com/s4wave/spacewave/core/sobject/dexaccess"
	"github.com/s4wave/spacewave/core/transport"
	transport_slot "github.com/s4wave/spacewave/core/transport/slot"
	dex_solicit "github.com/s4wave/spacewave/db/dex/solicit"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// sessionTransportStatusError exposes the HTTP status of a cloud response.
type sessionTransportStatusError interface {
	// StatusCode returns the HTTP status code.
	StatusCode() int
}

// sessionTransportUnauthorized reports whether the cloud rejected the Session
// credential, which the Session repairs by registering again.
func sessionTransportUnauthorized(err error) bool {
	var statusErr sessionTransportStatusError
	return errors.As(err, &statusErr) && statusErr.StatusCode() == http.StatusUnauthorized
}

// sessionTransportSlot holds one Session's direct transport. Every start
// replaces the one before, so the slot compares no configuration.
type sessionTransportSlot = transport_slot.Slot[*transport.SessionTransport, struct{}]

// sessionTransports holds the transport slot of each Session of an account.
type sessionTransports struct {
	// mtx guards slots.
	mtx sync.Mutex
	// slots holds each slot by Session ID. A slot stays once it exists, so a
	// caller waiting for a Session's next transport keeps watching the same one.
	slots map[string]*sessionTransportSlot
}

// sessionTransport returns the transport slot of a Session.
func (a *ProviderAccount) sessionTransport(sessionID string) *sessionTransportSlot {
	// Build the slot on first use.
	a.transports.mtx.Lock()
	defer a.transports.mtx.Unlock()
	slot := a.transports.slots[sessionID]
	if slot == nil {
		slot = transport_slot.New[*transport.SessionTransport, struct{}](a.le.WithField("session-id", sessionID), providerBackoff, nil)
		if a.transports.slots == nil {
			a.transports.slots = make(map[string]*sessionTransportSlot)
		}
		a.transports.slots[sessionID] = slot
	}
	return slot
}

// startSessionTransport replaces a Session's transport with one that runs until
// ctx ends, and waits until it is ready.
func (a *ProviderAccount) startSessionTransport(
	ctx context.Context,
	sessionID string,
	sessionKey crypto.PrivKey,
	signalingURL string,
) (*transport.SessionTransport, error) {
	st, _, err := a.sessionTransport(sessionID).Ensure(ctx, ctx, struct{}{}, transport_slot.PolicyReplace, func() (*transport.SessionTransport, error) {
		return a.buildSessionTransport(sessionKey, signalingURL)
	})
	return st, err
}

// buildSessionTransport builds a transport that admits this account's Sessions
// and the members of its Spaces.
func (a *ProviderAccount) buildSessionTransport(sessionKey crypto.PrivKey, signalingURL string) (*transport.SessionTransport, error) {
	// Authorize peers against the account, and mount its SharedObjects only
	// through the account.
	options := append([]transport.SessionTransportOption{}, a.p.transportOptions...)
	options = append(options,
		transport.WithStartupRetry(),
		transport.WithPeerAuthorizer(a.authorizeAccountSession),
		transport.WithPeerAuthorizationWatch(a.watchAccountSessions),
		transport.WithLinkAuthorizer(a.authorizeSpaceMember),
		transport.WithSpaceAuthorizer(a.authorizeSpaceReader),
		transport.WithSpaceWriterAuthorizer(a.authorizeSpaceWriter),
		transport.WithSpaceMemberWatch(a.watchSpaceMembers),
		transport.WithDEXRequestAuthorizer(a.authorizeDEXRequest),
		transport.WithBridgeDirectiveFilter(func(di directive.Instance) (bool, error) {
			_, isMount := di.GetDirective().(sobject.MountSharedObject)
			return !isMount, nil
		}),
	)
	return transport.NewSessionTransport(a.le, a.p.b, sessionKey, signalingURL, a.p.signingEnvPfx, options...)
}

// authorizeDEXRequest retains the SharedObject authority source for one peer.
func (a *ProviderAccount) authorizeDEXRequest(ctx context.Context, config *dex_solicit.Config, requester peer.ID) (dex_solicit.RequestAccess, error) {
	// Mount only the SharedObject referenced by this DEX protocol context.
	ref := a.buildSharedObjectRef(string(config.GetProtocolContext()))
	object, releaseObject, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return nil, err
	}

	// Keep the cloud SharedObject watch so an authorized successor can backfill.
	swObject, ok := object.(*SharedObject)
	if !ok {
		releaseObject()
		return nil, errors.New("DEX protocol context did not mount a cloud SharedObject")
	}
	return sharedobject_dexaccess.NewSharedObjectRequestAccess(ctx, swObject.ctx, swObject.GetSOHost(), requester, releaseObject)
}

// getSessionBusForSession returns the live child bus and falls back to the
// account parent bus when direct transport is absent or has exited.
func (a *ProviderAccount) getSessionBusForSession(sessionID string) bus.Bus {
	// Prefer the running transport's bus.
	if st := a.sessionTransport(sessionID).Get(); st != nil {
		if child := st.GetChildBus(); child != nil {
			return child
		}
	}
	if a.p != nil {
		return a.p.b
	}
	return nil
}
