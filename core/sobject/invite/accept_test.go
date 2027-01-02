package sobject_invite

import (
	"context"
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/sobject"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
)

// acceptSpaceID is the Space the acceptance tests invite to.
const acceptSpaceID = "space-accept"

// peerStream is a mounted stream authenticated as one peer.
type peerStream struct {
	link.MountedStream
	// id is the authenticated remote peer.
	id peer.ID
}

// GetPeerID returns the authenticated remote peer.
func (s *peerStream) GetPeerID() peer.ID { return s.id }

// acceptFixture is an invite server whose one Space already holds the redeemer.
type acceptFixture struct {
	// server serves the invite.
	server *server
	// ctx carries the redeemer's authenticated stream.
	ctx context.Context
	// key is the redeemer's key.
	key crypto.PrivKey
	// token is the raw invite token.
	token []byte
	// lookups counts invite lookups, as a value per lookup.
	lookups chan struct{}
}

// newAcceptFixture starts a server whose host waits for durable state with
// waitDurable.
func newAcceptFixture(t *testing.T, waitDurable func(context.Context) error) *acceptFixture {
	// Create the Space with the redeemer as its owner.
	t.Helper()
	key, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	steps := block_transform.NewStepFactorySet()
	steps.AddStepFactory(transform_blockenc.NewStepFactory())
	state, _, err := sobject.BuildGenesisSOState(nil, steps, acceptSpaceID, key, []byte("genesis"))
	if err != nil {
		t.Fatal(err)
	}

	// Serve the state from a host with the test's durability wait.
	states := ccontainer.NewCContainer(state)
	host := sobject.NewSOHost(t.Context(), func(context.Context, string, func()) (ccontainer.Watchable[*sobject.SOState], func(), error) {
		return states, func() {}, nil
	}, nil, acceptSpaceID, &sobject.SOHostSyncFuncs{WaitDurable: waitDurable})

	// Serve one untargeted WRITER invite.
	token := []byte("raw-invite-token")
	hash := sha256.Sum256(token)
	f := &acceptFixture{
		ctx:     link.WithMountedStreamContext(t.Context(), &peerStream{id: id}),
		key:     key,
		token:   token,
		lookups: make(chan struct{}, 16),
	}
	f.server = &server{h: Handlers{Lookup: func(context.Context, []byte) (*InviteLookupResult, error) {
		f.lookups <- struct{}{}
		return &InviteLookupResult{
			Host:           host,
			SharedObjectID: acceptSpaceID,
			Invite: &sobject.SOInvite{
				InviteId:  "invite-1",
				TokenHash: hash[:],
				Role:      sobject.SOParticipantRole_SOParticipantRole_WRITER,
			},
		}, nil
	}}}
	return f
}

// accept redeems the invite, claiming accountID.
func (f *acceptFixture) accept(accountID string) (*AcceptInviteResponse, error) {
	resp, err := BuildJoinResponse("invite-1", accountID, f.key)
	if err != nil {
		return nil, err
	}
	return f.server.AcceptInvite(f.ctx, &AcceptInviteRequest{JoinResponse: resp, StorageJoinResponse: resp, Token: f.token})
}

// TestAcceptInviteAnswersOutsideLock checks that one acceptance waiting for
// durable state does not hold up another.
func TestAcceptInviteAnswersOutsideLock(t *testing.T) {
	// Hold every acceptance in its durability wait.
	waiting, release := make(chan struct{}, 2), make(chan struct{})
	f := newAcceptFixture(t, func(ctx context.Context) error {
		waiting <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	// Start two acceptances, and require both to reach the wait together.
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := f.accept("")
			results <- err
		}()
	}
	timeout := time.After(10 * time.Second)
	for i := range 2 {
		select {
		case <-waiting:
		case err := <-results:
			t.Fatalf("acceptance ended before its durability wait: %v", err)
		case <-timeout:
			t.Fatalf("%d of 2 acceptances reached the durability wait", i)
		}
	}

	// Let both finish.
	close(release)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}

// TestAcceptInviteRefusesOversizedRequest checks that an account claim no
// provider would make is refused before the invite is looked up.
func TestAcceptInviteRefusesOversizedRequest(t *testing.T) {
	// Accept a request of ordinary size.
	f := newAcceptFixture(t, nil)
	if _, err := f.accept("account"); err != nil {
		t.Fatal(err)
	}
	<-f.lookups

	// Refuse the oversized claim.
	_, err := f.accept(strings.Repeat("a", 1<<20))
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized request: err = %v, want a size refusal", err)
	}
	if len(f.lookups) != 0 {
		t.Fatal("the oversized request reached the invite lookup")
	}
}
