package duetbridge

import (
	"crypto/rand"
	"slices"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/net/peer"
)

const (
	// pairLifetime is how long a pairing request waits for the admin.
	pairLifetime = 10 * time.Minute
	// maxPairRequests bounds the pairing requests kept at one time.
	maxPairRequests = 10
	// codeAlphabet leaves out the characters people mistake for each other.
	// Its 32 characters let one random byte choose each without bias.
	codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

var (
	// errPairFull reports that no further pairing request fits.
	errPairFull = errors.New("too many pairing requests are waiting")
	// errPairGone reports a pairing request that expired or was decided.
	errPairGone = errors.New("the pairing request expired or was already decided")
)

// pairRequest is a client key that asked to be paired.
type pairRequest struct {
	// peer names the key.
	peer peer.ID
	// code is what the admin compares with the client's output.
	code string
	// status is one of the duetmail pairing states.
	status string
	// expiresAt is when the request ends, decided or not.
	expiresAt time.Time
}

// pairDesk holds the pairing requests. They live in memory only, so a restart
// drops them and the client asks again.
type pairDesk struct {
	// keys receives each approved key.
	keys *keyStore
	// clock returns the current time.
	clock func() time.Time
	// bcast guards requests and wakes the clients that wait for a decision.
	bcast broadcast.Broadcast
	// requests is ordered by arrival.
	requests []pairRequest
}

// request opens a pairing request for id, replacing its earlier one.
func (d *pairDesk) request(id peer.ID) (pairRequest, error) {
	// Choose the code.
	code, err := newPairCode()
	if err != nil {
		return pairRequest{}, err
	}

	// Drop the earlier request of this key and refuse to grow without bound.
	locked := d.bcast.Lock()
	defer locked.Unlock()
	d.requests = slices.DeleteFunc(d.requests, func(r pairRequest) bool {
		return r.peer == id || !d.clock().Before(r.expiresAt)
	})
	if len(d.requests) >= maxPairRequests {
		return pairRequest{}, errPairFull
	}

	// Add the new request.
	req := pairRequest{peer: id, code: code, status: duetmail.PairPending, expiresAt: d.clock().Add(pairLifetime)}
	d.requests = append(d.requests, req)
	locked.Broadcast()
	return req, nil
}

// get returns the request of id and a channel that closes on the next change.
func (d *pairDesk) get(id peer.ID) (req pairRequest, ok bool, changed <-chan struct{}) {
	// Look the request up and subscribe under one lock.
	locked := d.bcast.Lock()
	defer locked.Unlock()
	i := slices.IndexFunc(d.requests, func(r pairRequest) bool {
		return r.peer == id && d.clock().Before(r.expiresAt)
	})
	if i < 0 {
		return pairRequest{}, false, locked.WaitCh()
	}
	return d.requests[i], true, locked.WaitCh()
}

// pending returns the requests that wait for the admin, oldest first.
func (d *pairDesk) pending() []pairRequest {
	locked := d.bcast.Lock()
	defer locked.Unlock()
	return slices.DeleteFunc(slices.Clone(d.requests), func(r pairRequest) bool {
		return r.status != duetmail.PairPending || !d.clock().Before(r.expiresAt)
	})
}

// decide approves or rejects the waiting request that has code. The code names
// one request, so a key that asked again needs a new decision.
func (d *pairDesk) decide(code string, approve bool) error {
	// Find the request, which must still be waiting.
	locked := d.bcast.Lock()
	defer locked.Unlock()
	i := slices.IndexFunc(d.requests, func(r pairRequest) bool {
		return r.code == code && r.status == duetmail.PairPending && d.clock().Before(r.expiresAt)
	})
	if i < 0 {
		return errPairGone
	}

	// Pair the key before the client learns that it was approved.
	status := duetmail.PairRejected
	if approve {
		if err := d.keys.add(d.requests[i].peer); err != nil {
			return err
		}
		status = duetmail.PairApproved
	}
	d.requests[i].status = status
	locked.Broadcast()
	return nil
}

// newPairCode returns a random code of two groups of four characters.
func newPairCode() (string, error) {
	// Map each random byte to one of the 32 characters.
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	for i, b := range raw {
		raw[i] = codeAlphabet[int(b)%len(codeAlphabet)]
	}
	return string(raw[:4]) + "-" + string(raw[4:]), nil
}
