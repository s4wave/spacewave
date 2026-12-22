package mailbox

import (
	"context"

	"github.com/pkg/errors"
)

// Request identifies a request this account sent to join a Space.
type Request struct {
	// SpaceID is the Space's shared object ID.
	SpaceID string
	// InviteID is the redeemed invite.
	InviteID string
	// PeerID is the peer that asked to join.
	PeerID string
}

// SetRequestStatus records the status of a sent request.
func (m *Mailbox) SetRequestStatus(req Request, status string) {
	m.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if m.setRequest(req, status) {
			broadcast()
		}
	})
}

// WaitDecision waits until a sent request is decided and returns its status.
func (m *Mailbox) WaitDecision(ctx context.Context, req Request) (string, error) {
	// Require a whole request, which no status is recorded without.
	if !req.valid() {
		return "", errors.New("shared object id, invite id, and peer id are required")
	}

	// Read the status after each change until it is a decision.
	for {
		var status string
		var changed <-chan struct{}
		m.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			status, changed = m.requests[req], getWaitCh()
		})
		if status != "" && status != statusPending {
			return status, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-changed:
		}
	}
}

// setRequest records the status of a request and reports whether it changed.
// The caller holds bcast.
func (m *Mailbox) setRequest(req Request, status string) bool {
	if !req.valid() || status == "" || m.requests[req] == status {
		return false
	}
	m.requests[req] = status
	return true
}

// valid reports whether every part of the request is set.
func (r Request) valid() bool {
	return r.SpaceID != "" && r.InviteID != "" && r.PeerID != ""
}
