package provider_spacewave

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// configLaneServer serves the config-state post and the config chain of one
// object. Its chain is what the cloud has committed.
type configLaneServer struct {
	srv        *httptest.Server
	posts      atomic.Int32
	chainReads atomic.Int32

	mu sync.Mutex
	// status is the reply to a post, 200 when zero.
	status int
	// code is the cloud error code a refused post carries.
	code string
	// onPost runs before the reply to a post.
	onPost func()
	// chainStatus is the reply to a chain read, 200 when zero.
	chainStatus int
	// chain is the committed config chain.
	chain []*sobject.SOConfigChange
	// epochs are the key epochs the chain response carries.
	epochs []*sobject.SOKeyEpoch
}

// newConfigLaneServer serves chain and epochs.
func newConfigLaneServer(t *testing.T, epochs []*sobject.SOKeyEpoch, chain ...*sobject.SOConfigChange) *configLaneServer {
	s := &configLaneServer{chain: chain, epochs: epochs}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		status, code, onPost, chainStatus := s.status, s.code, s.onPost, s.chainStatus
		resp := &sobject.SOConfigChainResponse{ConfigChanges: s.chain, KeyEpochs: s.epochs}
		s.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/config-state"):
			s.posts.Add(1)
			if onPost != nil {
				onPost()
			}
			if status != 0 {
				w.WriteHeader(status)
				if code != "" {
					_, _ = w.Write([]byte(`{"code":"` + code + `"}`))
				}
				return
			}
			w.Header().Set("Content-Type", "application/protobuf")
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/config-chain"):
			s.chainReads.Add(1)
			if chainStatus != 0 {
				w.WriteHeader(chainStatus)
				return
			}
			data, err := resp.MarshalVT()
			if err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/protobuf")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		default:
			t.Errorf("unexpected route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// commit replaces the committed chain, as another writer or the post would.
func (s *configLaneServer) commit(chain ...*sobject.SOConfigChange) {
	s.mu.Lock()
	s.chain = chain
	s.mu.Unlock()
}

// reply sets the post reply and the action that runs before it.
func (s *configLaneServer) reply(status int, onPost func()) {
	s.refuse(status, "", onPost)
}

// refuse sets the post reply to status with the cloud error code, and the
// action that runs before it.
func (s *configLaneServer) refuse(status int, code string, onPost func()) {
	s.mu.Lock()
	s.status, s.code, s.onPost = status, code, onPost
	s.mu.Unlock()
}

// refuseChain sets the reply to a chain read, 200 when zero.
func (s *configLaneServer) refuseChain(status int) {
	s.mu.Lock()
	s.chainStatus = status
	s.mu.Unlock()
}

// configLaneFixture is one object whose verified state persists to account.
type configLaneFixture struct {
	initial *sobject.SOState
	genesis *sobject.SOConfigChange
	key     crypto.PrivKey
	peerID  peer.ID
	account *ProviderAccount
	server  *configLaneServer
}

// newConfigLaneFixture builds an object whose cloud chain holds its genesis.
func newConfigLaneFixture(t *testing.T) *configLaneFixture {
	initial, genesis, key := newTestGenesisChain(t)
	return &configLaneFixture{
		initial: initial, genesis: genesis, key: key, peerID: mustPeerID(t, key),
		account: &ProviderAccount{objStore: newSyncTestKvStore()},
		server:  newConfigLaneServer(t, initial.GetKeyEpochs(), genesis),
	}
}

// host builds a config-lane host on the fixture's store: the genesis state
// when cache is nil, else the host a mount hydrates from cache.
func (f *configLaneFixture) host(t *testing.T, cache *api.VerifiedSOStateCache) *cloudSOHost {
	client := newTestPublicationClient(f.server.srv, f.key, f.peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	initial := f.initial
	if cache != nil {
		initial = nil
	}
	h := newLaneTestHost(t, client, syncer, f.account, initial, f.peerID)
	syncer.conf.ConfigLane = true
	if cache == nil {
		h.peerState = f.initial.Clone()
		return h
	}
	h.stateCtr = ccontainer.NewCContainer[*sobject.SOState](nil)
	h.hydrateVerifiedStateCache(cache)
	return h
}

// stored returns the pending change the store holds.
func (f *configLaneFixture) stored(t *testing.T) *api.PendingSOConfigPublication {
	t.Helper()
	cache, err := f.account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	return cache.GetPendingConfig()
}

// remount hydrates a new host from the store, as the next mount does.
func (f *configLaneFixture) remount(t *testing.T) *cloudSOHost {
	t.Helper()
	cache, err := f.account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	return f.host(t, cache)
}

// queueInvite queues an invite change of the genesis config on h.
func queueInvite(t *testing.T, f *configLaneFixture, h *cloudSOHost) (*sobject.SOConfigChange, []byte) {
	t.Helper()
	change := signInviteChange(t, f.initial, f.key)
	data, err := change.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	revision, err := h.queueConfig(t.Context(), change, &api.PostConfigStateRequest{ConfigChange: data})
	if err != nil {
		t.Fatal(err)
	}
	return change, revision
}

// publishOnce drives the pending change of h until it is decided or the
// host closed.
func publishOnce(t *testing.T, h *cloudSOHost) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h.publishPendingConfig(ctx)
	if ctx.Err() != nil {
		t.Fatal("publication did not finish")
	}
}

// assertHead checks that h holds want as its accepted and verified config
// head.
func assertHead(t *testing.T, h *cloudSOHost, want []byte) {
	t.Helper()
	got := h.stateCtr.GetValue().GetConfig().GetConfigChainHash()
	if !bytes.Equal(got, want) || !bytes.Equal(h.lastConfigChainHash, want) {
		t.Fatalf("accepted head %x verified %x; want %x", got, h.lastConfigChainHash, want)
	}
}

// TestConfigLaneRestartReconciles restarts a host with a stored queued
// change. The remount loads it as reconciling, never posts a change the
// verified chain already holds, posts one whose base is still the head only
// after the lane work accepted before it reaches the cloud, and keeps the
// pending publication throughout.
func TestConfigLaneRestartReconciles(t *testing.T) {
	for _, committed := range []bool{true, false} {
		t.Run(map[bool]string{true: "committed", false: "uncommitted"}[committed], func(t *testing.T) {
			// Queue a change behind one local operation, then end the host.
			f := newConfigLaneFixture(t)
			a := f.host(t, nil)
			if err := writeLocalOperation(t, a, f.key); err != nil {
				t.Fatal(err)
			}
			change, revision := queueInvite(t, f, a)
			if p := f.stored(t); p.GetPhase() != api.PendingSOConfigPhase_PendingSOConfigPhase_QUEUED || p.GetPrerequisiteLane() != 1 {
				t.Fatalf("stored change = %v; want queued behind lane 1", p)
			}
			a.close()
			if err := a.awaitConfig(t.Context(), revision); !errors.Is(err, sobject.ErrStateWriteUnknown) {
				t.Fatalf("await on the ended host = %v; want an unknown outcome", err)
			}
			if committed {
				f.server.commit(f.genesis, change)
			}

			// The remount loads the change as reconciling, still a writer.
			b := f.remount(t)
			if b.pendingConfig.GetPhase() != api.PendingSOConfigPhase_PendingSOConfigPhase_RECONCILING || b.configDeparts {
				t.Fatalf("hydrated change = %v departs %v; want reconciling", b.pendingConfig, b.configDeparts)
			}
			assertHead(t, b, f.initial.GetConfig().GetConfigChainHash())

			if !committed {
				// The post waits for the operation lane accepted before it.
				done := make(chan struct{})
				go func() {
					defer close(done)
					publishOnce(t, b)
				}()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				if err := b.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
					return b.pendingConfig.GetPhase() == api.PendingSOConfigPhase_PendingSOConfigPhase_QUEUED, nil
				}); err != nil {
					t.Fatalf("reconcile did not queue the change again: %v", err)
				}
				select {
				case <-done:
					t.Fatal("publication finished before its prerequisite")
				case <-time.After(100 * time.Millisecond):
				}
				if n := f.server.posts.Load(); n != 0 {
					t.Fatalf("posts before the prerequisite = %d; want 0", n)
				}
				if step, _ := b.configChangeState(); step.GetUploads() == nil ||
					step.GetChangeType() != sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE {
					t.Fatalf("step behind the prerequisite = %v; want the invite waiting for uploads", step)
				}

				// Retire the lane, as its acknowledgment does.
				release, err := b.lockAccept(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
					b.pending = nil
					broadcast()
				})
				release()
				<-done
			} else {
				publishOnce(t, b)
			}

			// The change is accepted once, with nothing posted twice.
			want := map[bool]int32{true: 0, false: 1}[committed]
			if n := f.server.posts.Load(); n != want {
				t.Fatalf("posts = %d; want %d", n, want)
			}
			if p := f.stored(t); p.GetPhase() != api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED || !bytes.Equal(p.GetRevision(), revision) {
				t.Fatalf("stored change = %v; want accepted", p)
			}
			assertHead(t, b, revision)
			if err := b.awaitConfig(t.Context(), revision); err != nil {
				t.Fatalf("await accepted change: %v", err)
			}
			if step, _ := b.configChangeState(); step != nil {
				t.Fatalf("step after the decision = %v; want none", step)
			}
			cache, err := f.account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
			if err != nil {
				t.Fatal(err)
			}
			if committed && len(cache.GetPendingPublication().GetLanes().GetBatches()) != 1 {
				t.Fatalf("stored lanes = %v; want the operation kept", cache.GetPendingPublication())
			}
		})
	}
}

// TestConfigLaneNeverInventsAuthority tries to make a pending change grant
// authority the cloud never accepted, or lose a change the cloud did
// accept: a conflicting head, a lost reply, and a commit that lands after
// the host closed.
func TestConfigLaneNeverInventsAuthority(t *testing.T) {
	t.Run("conflict", func(t *testing.T) {
		// Another change of the same base wins while ours is refused.
		f := newConfigLaneFixture(t)
		h := f.host(t, nil)
		change, revision := queueInvite(t, f, h)
		other, err := sobject.BuildSOConfigChange(testSharedObjectID, f.initial.GetConfig(), f.initial.GetConfig(),
			sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES, f.key, nil)
		if err != nil {
			t.Fatal(err)
		}
		otherHash, err := sobject.HashSOConfigChange(other)
		if err != nil {
			t.Fatal(err)
		}
		f.server.commit(f.genesis, other)
		f.server.reply(http.StatusConflict, nil)
		publishOnce(t, h)

		// The winner is the head; ours is a conflict and grants nothing.
		if p := f.stored(t); p.GetPhase() != api.PendingSOConfigPhase_PendingSOConfigPhase_CONFLICT {
			t.Fatalf("stored change = %v; want a conflict", p)
		}
		assertHead(t, h, otherHash)
		if err := h.awaitConfig(t.Context(), revision); !errors.Is(err, sobject.ErrConfigChainHeadMismatch) {
			t.Fatalf("await = %v; want a head mismatch", err)
		}

		// The stale change cannot queue again on the moved head.
		data, err := change.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.queueConfig(t.Context(), change, &api.PostConfigStateRequest{ConfigChange: data}); !errors.Is(err, sobject.ErrConfigChainHeadMismatch) {
			t.Fatalf("requeue = %v; want a head mismatch", err)
		}
		if n := f.server.posts.Load(); n != 1 {
			t.Fatalf("posts = %d; want 1", n)
		}
	})

	t.Run("lost reply", func(t *testing.T) {
		// The cloud commits the post but the reply fails.
		f := newConfigLaneFixture(t)
		h := f.host(t, nil)
		change, revision := queueInvite(t, f, h)
		f.server.reply(http.StatusBadGateway, func() { f.server.commit(f.genesis, change) })
		publishOnce(t, h)

		// The chain settles it as accepted without a second post.
		if n := f.server.posts.Load(); n != 1 {
			t.Fatalf("posts = %d; want 1", n)
		}
		if p := f.stored(t); p.GetPhase() != api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED {
			t.Fatalf("stored change = %v; want accepted", p)
		}
		assertHead(t, h, revision)
	})

	t.Run("commit after close", func(t *testing.T) {
		// The host closes while its post is in flight, and the cloud commits.
		f := newConfigLaneFixture(t)
		h := f.host(t, nil)
		change, revision := queueInvite(t, f, h)
		f.server.reply(0, func() {
			f.server.commit(f.genesis, change)
			h.close()
		})
		publishOnce(t, h)

		// The closed host installs nothing and keeps the change stored.
		assertHead(t, h, f.initial.GetConfig().GetConfigChainHash())
		if p := f.stored(t); p.GetPhase() != api.PendingSOConfigPhase_PendingSOConfigPhase_QUEUED || !bytes.Equal(p.GetRevision(), revision) {
			t.Fatalf("stored change = %v; want it kept queued", p)
		}
		if err := h.awaitConfig(t.Context(), revision); !errors.Is(err, sobject.ErrStateWriteUnknown) {
			t.Fatalf("await = %v; want an unknown outcome", err)
		}

		// The next mount settles it from the chain without posting again.
		b := f.remount(t)
		publishOnce(t, b)
		if n := f.server.posts.Load(); n != 1 {
			t.Fatalf("posts = %d; want 1", n)
		}
		if p := f.stored(t); p.GetPhase() != api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED {
			t.Fatalf("stored change = %v; want accepted", p)
		}
		assertHead(t, b, revision)
	})
}

// TestConfigCommitNeverRepostsAccepted commits a change off the config lane
// while a cloud snapshot moves the held head past it before the apply. The
// caller retries only on a conflict, so the committed change must not read
// as one: it is accepted from the cloud's chain and posted once.
func TestConfigCommitNeverRepostsAccepted(t *testing.T) {
	// Build the committed change and a later one on top of it.
	f := newConfigLaneFixture(t)
	h := f.host(t, nil)
	h.syncer.conf.ConfigLane = false
	change := signInviteChange(t, f.initial, f.key)
	changeCfg, err := configWithConfigChangeHash(change)
	if err != nil {
		t.Fatal(err)
	}
	later, err := sobject.BuildSOConfigChange(testSharedObjectID, changeCfg, changeCfg,
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES, f.key, nil)
	if err != nil {
		t.Fatal(err)
	}
	laterCfg, err := configWithConfigChangeHash(later)
	if err != nil {
		t.Fatal(err)
	}

	// The cloud commits both, and its snapshot reaches the host before the
	// post's reply.
	f.server.reply(0, func() {
		f.server.commit(f.genesis, change, later)
		release, err := h.lockAccept(t.Context())
		if err != nil {
			t.Error(err)
			return
		}
		defer release()
		snapshot := f.initial.Clone()
		snapshot.Config = laterCfg
		if err := h.acceptCloudSnapshot(t.Context(), snapshot, 1); err != nil {
			t.Error(err)
		}
	})

	// Retry as the callers do, only on a conflict.
	for range maxWriteRetries {
		err = h.commitConfigState(t.Context(), h.client, change, nil, nil, nil)
		if !isConfigConflict(err) {
			break
		}
	}
	if err != nil {
		t.Fatalf("commit = %v; want accepted", err)
	}
	if n := f.server.posts.Load(); n != 1 {
		t.Fatalf("posts = %d; want 1", n)
	}
	assertHead(t, h, laterCfg.GetConfigChainHash())
}

// TestConfigLaneRefusalOfSentChange refuses the post of a change. A change
// never sent is decided by the refusal, a gated account apart from a revoked
// signer. A sent change, which the cloud may already hold, is decided by the
// verified chain: a refused repost never reports a committed change refused.
func TestConfigLaneRefusalOfSentChange(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sent      bool
		committed bool
		code      string
		want      api.PendingSOConfigPhase
		wantErr   error
	}{
		{"unsent revoked", false, false, "rbac_denied", api.PendingSOConfigPhase_PendingSOConfigPhase_REVOKED, errConfigRevoked},
		{"unsent gated", false, false, "account_read_only", api.PendingSOConfigPhase_PendingSOConfigPhase_GATED, errConfigWriteGated},
		{"sent committed gated", true, true, "account_read_only", api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED, nil},
		{"sent committed revoked", true, true, "rbac_denied", api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED, nil},
		{"sent uncommitted revoked", true, false, "rbac_denied", api.PendingSOConfigPhase_PendingSOConfigPhase_REVOKED, errConfigRevoked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Queue a change, remounting to mark it sent.
			f := newConfigLaneFixture(t)
			h := f.host(t, nil)
			change, revision := queueInvite(t, f, h)
			if tc.sent {
				h.close()
				h = f.remount(t)
			}

			// The cloud refuses the post, after committing an earlier copy
			// when the case says so.
			f.server.refuse(http.StatusForbidden, tc.code, func() {
				if tc.committed {
					f.server.commit(f.genesis, change)
				}
			})
			publishOnce(t, h)

			// The refusal decides only what the chain does not.
			if n := f.server.posts.Load(); n != 1 {
				t.Fatalf("posts = %d; want 1", n)
			}
			if p := f.stored(t); p.GetPhase() != tc.want {
				t.Fatalf("stored change = %v; want %v", p, tc.want)
			}
			if err := h.awaitConfig(t.Context(), revision); !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Fatalf("await = %v; want %v", err, tc.wantErr)
			}
			if tc.committed {
				assertHead(t, h, revision)
			}
		})
	}
}

// TestConfigLaneUnknownSelfRemovalDeparts queues the local peer's own
// removal, loses the post's reply after the cloud commits it, and leaves the
// chain unreadable, as it is for a removed peer. The outcome is unknown, and
// the host must still refuse local operations the cloud would never take.
func TestConfigLaneUnknownSelfRemovalDeparts(t *testing.T) {
	// Queue a change that leaves the local peer without write access.
	f := newConfigLaneFixture(t)
	h := f.host(t, nil)
	next := f.initial.GetConfig().CloneVT()
	next.Participants = nil
	removal, err := sobject.BuildSOConfigChange(testSharedObjectID, f.initial.GetConfig(), next,
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT, f.key, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := removal.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	revision, err := h.queueConfig(t.Context(), removal, &api.PostConfigStateRequest{ConfigChange: data})
	if err != nil {
		t.Fatal(err)
	}
	if !h.configDeparts {
		t.Fatal("queued self-removal does not depart")
	}

	// The cloud commits it, the reply is lost, and the chain is refused.
	f.server.reply(http.StatusBadGateway, func() {
		f.server.commit(f.genesis, removal)
		f.server.refuseChain(http.StatusForbidden)
	})
	publishOnce(t, h)
	if err := h.awaitConfig(t.Context(), revision); !errors.Is(err, sobject.ErrStateWriteUnknown) {
		t.Fatalf("await = %v; want an unknown outcome", err)
	}

	// The host and the next mount still refuse local operations, and a
	// later change, which would replace the removal's record.
	if err := writeLocalOperation(t, h, f.key); !errors.Is(err, errLocalDeparting) {
		t.Fatalf("local operation = %v; want it refused", err)
	}
	h.close()
	b := f.remount(t)
	if err := writeLocalOperation(t, b, f.key); !errors.Is(err, errLocalDeparting) {
		t.Fatalf("local operation after remount = %v; want it refused", err)
	}
	invite := signInviteChange(t, f.initial, f.key)
	data, err = invite.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.queueConfig(t.Context(), invite, &api.PostConfigStateRequest{ConfigChange: data}); !errors.Is(err, errLocalDeparting) {
		t.Fatalf("change after the removal = %v; want it refused", err)
	}
	if err := writeLocalOperation(t, b, f.key); !errors.Is(err, errLocalDeparting) {
		t.Fatalf("local operation after a refused change = %v; want it refused", err)
	}
}

// TestConfigLaneHydrateKeepsPrerequisite stores a change queued behind local
// work while publication lanes are off, then remounts with them on. The work
// converts to new lanes, and the change must wait for all of them, since all
// of it was accepted before the change.
func TestConfigLaneHydrateKeepsPrerequisite(t *testing.T) {
	// Queue a change behind one operation on the whole-queue path.
	f := newConfigLaneFixture(t)
	a := f.host(t, nil)
	a.syncer.conf.PublicationLanes = false
	if err := writeLocalOperation(t, a, f.key); err != nil {
		t.Fatal(err)
	}
	queueInvite(t, f, a)
	a.close()

	// The remount converts the work to lanes the change waits for.
	b := f.remount(t)
	lanes := b.pending.GetLanes()
	if lanesEmpty(lanes) {
		t.Fatalf("remount holds no lanes: %v", b.pending)
	}
	if prereq := b.pendingConfig.GetPrerequisiteLane(); maxLaneID(lanes) > prereq {
		t.Fatalf("change waits for lanes up to %d; the work reaches %d", prereq, maxLaneID(lanes))
	}
}

// TestConfigLaneQueuesOnSnapshotHead moves the accepted head past the
// verified one through a cloud snapshot, then queues a change signed on the
// accepted head. The queue verifies the chain to that head instead of
// refusing the change as stale.
func TestConfigLaneQueuesOnSnapshotHead(t *testing.T) {
	// The cloud commits a change, and its snapshot reaches the host first.
	f := newConfigLaneFixture(t)
	h := f.host(t, nil)
	committed := signInviteChange(t, f.initial, f.key)
	committedCfg, err := configWithConfigChangeHash(committed)
	if err != nil {
		t.Fatal(err)
	}
	f.server.commit(f.genesis, committed)
	release, err := h.lockAccept(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := f.initial.Clone()
	snapshot.Config = committedCfg
	err = h.acceptCloudSnapshot(t.Context(), snapshot, 1)
	release()
	if err != nil {
		t.Fatal(err)
	}

	// A change signed on the accepted head queues.
	change, err := sobject.BuildSOConfigChange(testSharedObjectID, committedCfg, committedCfg,
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES, f.key, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := change.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.queueConfig(t.Context(), change, &api.PostConfigStateRequest{ConfigChange: data}); err != nil {
		t.Fatalf("queue on the accepted head = %v", err)
	}
	assertHead(t, h, committedCfg.GetConfigChainHash())
}

// TestConfigLaneOffWithoutWriteBarrier turns the write barrier off with a
// change stored. The config lane is off with it, so no host settles the
// change over a later mount's cache: the stored change is neither posted nor
// settled, and refuses no local operation, until a mount with the barrier.
func TestConfigLaneOffWithoutWriteBarrier(t *testing.T) {
	// Store a change behind the barrier, then turn the barrier off.
	f := newConfigLaneFixture(t)
	a := f.host(t, nil)
	queueInvite(t, f, a)
	a.close()
	cloudWriteBarrierOff = true
	t.Cleanup(func() { cloudWriteBarrierOff = false })

	// The remount takes no lane and leaves the change stored.
	b := f.remount(t)
	if b.configLane() {
		t.Fatal("config lane on without the write barrier")
	}
	publishOnce(t, b)
	if n := f.server.posts.Load(); n != 0 {
		t.Fatalf("posts = %d; want 0", n)
	}
	if p := f.stored(t); p.GetPhase() != api.PendingSOConfigPhase_PendingSOConfigPhase_QUEUED {
		t.Fatalf("stored change = %v; want it kept queued", p)
	}
}

// TestConfigLaneStuckChangeNamesPhase holds a loaded change whose chain
// reads keep failing. The host shows the change retrying with the failure, a
// retry request runs the next attempt without the wait, and a writer queued
// behind it gives up with its context and names the phase it waited on.
func TestConfigLaneStuckChangeNamesPhase(t *testing.T) {
	// Load a stored change that cannot settle, and drive it.
	f := newConfigLaneFixture(t)
	a := f.host(t, nil)
	queueInvite(t, f, a)
	a.close()
	f.server.refuseChain(http.StatusInternalServerError)
	b := f.remount(t)
	runCtx, runCancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.publishPendingConfig(runCtx)
	}()
	defer func() {
		runCancel()
		<-done
	}()

	// The host shows the invite retrying with the failure.
	waitCtx, waitCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer waitCancel()
	var step *sobject.SOConfigChangeState
	for {
		var ch <-chan struct{}
		step, ch = b.configChangeState()
		if step.GetRetrying() != nil {
			break
		}
		select {
		case <-waitCtx.Done():
			t.Fatalf("step = %v; want retrying", step)
		case <-ch:
		}
	}
	if step.GetChangeType() != sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE ||
		step.GetRetrying().GetError() == "" || step.GetRetrying().GetFailingSince() == nil {
		t.Fatalf("retrying step = %v; want the invite with its failure and start", step)
	}

	// A retry request reads the chain again well before the wait ends.
	reads := f.server.chainReads.Load()
	b.retryConfigNow()
	retryCtx, retryCancel := context.WithTimeout(t.Context(), configRetryMin/2)
	defer retryCancel()
	for f.server.chainReads.Load() == reads {
		select {
		case <-retryCtx.Done():
			t.Fatal("retry request did not run the next attempt at once")
		case <-time.After(10 * time.Millisecond):
		}
	}

	// A second change waits for it until its context ends.
	change, err := sobject.BuildSOConfigChange(testSharedObjectID, f.initial.GetConfig(), f.initial.GetConfig(),
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES, f.key, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := change.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = b.queueConfig(ctx, change, &api.PostConfigStateRequest{ConfigChange: data})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "RECONCILING") {
		t.Fatalf("queue behind a stuck change = %v; want a deadline naming the reconciling phase", err)
	}
}

// TestConfigLaneAcceptPersistFailureEnds fails the persist of a change the
// cloud accepted. The host ends with the change still stored, and the next
// mount settles it from the chain without posting it again.
func TestConfigLaneAcceptPersistFailureEnds(t *testing.T) {
	// Queue a change, then fail every persist of a config entry.
	f := newConfigLaneFixture(t)
	a := f.host(t, nil)
	change, revision := queueInvite(t, f, a)
	persist := a.persistVerifiedStateCache
	a.persistVerifiedStateCache = func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
		if len(changes) != 0 {
			return errors.New("disk full")
		}
		return persist(ctx, cache, changes)
	}
	f.server.reply(0, func() { f.server.commit(f.genesis, change) })

	// The accepted change does not apply, so the host ends.
	publishOnce(t, a)
	if !a.closed {
		t.Fatal("host survived a failed persist of an accepted change")
	}
	a.close()
	if err := a.awaitConfig(t.Context(), revision); !errors.Is(err, sobject.ErrStateWriteUnknown) {
		t.Fatalf("await = %v; want an unknown outcome", err)
	}
	if p := f.stored(t); p.GetPhase() != api.PendingSOConfigPhase_PendingSOConfigPhase_QUEUED {
		t.Fatalf("stored change = %v; want still queued", p)
	}

	// The next mount accepts it from the chain.
	b := f.remount(t)
	publishOnce(t, b)
	if p := b.heldConfig(); p.GetPhase() != api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED {
		t.Fatalf("remounted change = %v; want accepted", p)
	}
	if n := f.server.posts.Load(); n != 1 {
		t.Fatalf("posts = %d; want 1", n)
	}
}
