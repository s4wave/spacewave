//go:build e2e

package onboarding_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ulid"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/mailbox"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_invite "github.com/s4wave/spacewave/core/sobject/invite"
	"github.com/s4wave/spacewave/core/space"
)

// TestConfigLaneSettlesOnce drives the three configuration writers of a cloud
// Space through a recording proxy in front of the coordinator: the owner
// creates an invite, accepts a second account's join request through the
// mailbox, and a second login of the owner's account rejoins on its first
// mount. It runs with config_lane on and off, and checks that each writer
// posts its change once, the coordinator commits it, and the configuration
// lists each new peer once.
//
// The lane changes no request the proxy can see: on and off, a change posts
// the same config-state body to the same route, and the lane differs only in
// which local lock it holds across the post. So the check cannot tell the
// two apart; it shows that each writer settles once either way.
func TestConfigLaneSettlesOnce(t *testing.T) {
	for _, lane := range []bool{true, false} {
		t.Run("config-lane="+strconv.FormatBool(lane), func(t *testing.T) {
			runConfigLaneSettlesOnce(t, lane)
		})
	}
}

// runConfigLaneSettlesOnce runs the invite, join and rejoin with config_lane
// set to lane.
func runConfigLaneSettlesOnce(t *testing.T, lane bool) {
	// Bound the run.
	ctx, cancel := context.WithTimeout(env.ctx, 4*time.Minute)
	t.Cleanup(cancel)
	conf := &provider_spacewave.SyncConfig{ConfigLane: lane}
	rec := newConfigRecorder(t)

	// Create the owner's account and give it what a Space needs.
	owner := newClientStack(ctx, t, conf, rec.url, "", nil)
	ownerName := "lane-" + ulid.NewULID()
	ownerPassword := []byte("test-password-" + ulid.NewULID())
	ownerEntry, err := owner.provider.CreateSpacewaveAccountAndSession(ctx, ownerName, ownerPassword, "", owner.sessions)
	if err != nil {
		t.Fatal(err)
	}
	ownerAccount := activateLaneAccount(ctx, t, owner.mount(ctx, t, ownerEntry))

	// Create the Space and mount its shared object.
	meta, err := space.NewSharedObjectMeta("Config lane")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := ownerAccount.CreateSharedObject(ctx, ulid.NewULID(), meta, "", "")
	if err != nil {
		t.Fatal(err)
	}
	ownerSO := mountLaneSO(ctx, t, owner, ownerAccount, ref)
	soID := ref.GetProviderResourceRef().GetId()

	// Create an invite.
	rec.reset()
	inviteMsg, err := ownerSO.CreateSOInviteOp(ctx, ownerSO.GetPrivKey(), ownerSO.GetProviderID(), &sobject.SOInvite{
		Role:    sobject.SOParticipantRole_SOParticipantRole_WRITER,
		MaxUses: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec.expect(t, "invite", soID, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE)

	// Join from a second account through the owner's mailbox, which the
	// owner accepts on its websocket notice.
	rec.reset()
	joiner := newClientStack(ctx, t, conf, rec.url, "", nil)
	joinerEntry, err := joiner.provider.CreateSpacewaveAccountAndSession(
		ctx, "lane-join-"+ulid.NewULID(), []byte("test-password-"+ulid.NewULID()), "", joiner.sessions,
	)
	if err != nil {
		t.Fatal(err)
	}
	joinerSess := joiner.mount(ctx, t, joinerEntry)
	joinerAccount := activateLaneAccount(ctx, t, joinerSess)
	joinerPeerID := joinLaneSpace(ctx, t, joinerSess, joinerAccount, inviteMsg)
	posts := rec.expect(
		t, "join", soID,
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT,
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES,
	)
	for _, inv := range posts[1].invites {
		if inv.GetInviteId() == inviteMsg.GetInviteId() && inv.GetUses() != 1 {
			t.Fatalf("join: invite records %d uses, want 1", inv.GetUses())
		}
	}
	expectLaneParticipant(ctx, t, "join", ownerSO, joinerPeerID)

	// Log in to the owner's account again, whose first mount enrolls its peer.
	rec.reset()
	second := newClientStack(ctx, t, conf, rec.url, "", nil)
	secondSess := second.mount(ctx, t, second.login(ctx, t, ownerName, ownerPassword))
	second.mountSpace(ctx, t, secondSess, ref)
	rec.expect(t, "rejoin", soID, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SELF_ENROLL_PEER)
	secondAccount := secondSess.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	expectLaneParticipant(ctx, t, "rejoin", mountLaneSO(ctx, t, second, secondAccount, ref), secondSess.GetPeerId().String())
	t.Logf("config_lane=%v: invite, join and rejoin each posted and committed once", lane)
}

// activateLaneAccount gives the account of sess an active subscription and a
// verified email, and waits for the session to see them.
func activateLaneAccount(ctx context.Context, t *testing.T, sess session.Session) *provider_spacewave.ProviderAccount {
	t.Helper()
	account := sess.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	setTestSubscriptionStatus(t, account.GetAccountID(), "active")
	setTestEmailVerified(t, ctx, account.GetAccountID(), "lane-"+ulid.NewULID()+"@example.com")
	account.BumpLocalEpoch()
	if _, err := waitForSubscriptionStatus(ctx, account, "active"); err != nil {
		t.Fatal(err)
	}
	return account
}

// mountLaneSO mounts the shared object of ref on account for the rest of the
// stack's life.
func mountLaneSO(
	ctx context.Context,
	t *testing.T,
	s *catalogStack,
	account *provider_spacewave.ProviderAccount,
	ref *sobject.SharedObjectRef,
) *provider_spacewave.SharedObject {
	t.Helper()
	so, rel, err := account.MountSharedObject(ctx, ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.rels = append(s.rels, rel)
	return so.(*provider_spacewave.SharedObject)
}

// joinLaneSpace submits a join request for the invite of msg from sess, waits
// for the owner to accept it, and returns the joining peer's ID.
func joinLaneSpace(
	ctx context.Context,
	t *testing.T,
	sess session.Session,
	account *provider_spacewave.ProviderAccount,
	msg *sobject.SOInviteMessage,
) string {
	t.Helper()
	soID, inviteID, peerID := msg.GetSharedObjectId(), msg.GetInviteId(), sess.GetPeerId().String()
	joinResp, err := sobject_invite.BuildJoinResponse(inviteID, "", sess.GetPrivKey())
	if err != nil {
		t.Fatal(err)
	}
	cli, err := account.GetSessionClient()
	if err != nil {
		t.Fatal(err)
	}
	request := mailbox.Request{SpaceID: soID, InviteID: inviteID, PeerID: peerID}
	requests := account.Mailbox()
	requests.SetRequestStatus(request, "pending")
	resp, err := cli.SubmitMailboxEntry(ctx, soID, &api.SubmitMailboxEntryRequest{
		InviteId:     inviteID,
		Token:        msg.GetToken(),
		JoinResponse: joinResp,
	})
	if err != nil {
		t.Fatal(err)
	}
	status := resp.GetStatus()
	if status != "accepted" {
		status, err = requests.WaitDecision(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
	}
	if status != "accepted" {
		t.Fatalf("join request %s, want accepted", status)
	}
	return peerID
}

// expectLaneParticipant checks that the configuration so holds lists peerID
// exactly once.
func expectLaneParticipant(ctx context.Context, t *testing.T, op string, so *provider_spacewave.SharedObject, peerID string) {
	t.Helper()
	snap, err := so.GetSharedObjectState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := snap.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	for _, p := range cfg.GetParticipants() {
		if p.GetPeerId() == peerID {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%s: configuration lists peer %s %d times, want 1", op, peerID, n)
	}
}

// configPost is one configuration post a client sent to the coordinator.
type configPost struct {
	// soID is the ID of the shared object the post changes.
	soID string
	// changeType is the posted change's type, or zero for a key epoch post.
	changeType sobject.SOConfigChangeType
	// seqno is the posted change's sequence number.
	seqno uint64
	// invites is the invite list the post carries.
	invites []*sobject.SOInvite
	// status is the coordinator's response status.
	status int
}

// configRecorder forwards clients' requests to the coordinator and records
// each configuration and key epoch post.
type configRecorder struct {
	// url is the recorder's base URL.
	url string
	// mu guards posts.
	mu sync.Mutex
	// posts lists the posts since the last reset, in arrival order.
	posts []configPost
}

// newConfigRecorder starts a recorder in front of the coordinator. Test
// cleanup stops it.
func newConfigRecorder(t *testing.T) *configRecorder {
	t.Helper()
	target, err := url.Parse(env.cloudURL)
	if err != nil {
		t.Fatal(err)
	}
	rec := &configRecorder{}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Forward anything but a configuration post unchanged.
		configState := strings.HasSuffix(r.URL.Path, "/config-state")
		if r.Method != http.MethodPost || (!configState && !strings.HasSuffix(r.URL.Path, "/key-epoch")) {
			proxy.ServeHTTP(w, r)
			return
		}

		// Decode the post, forward it, and record it with its status.
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		post := configPost{}
		if configState {
			post = decodeConfigPost(t, body)
		}
		post.soID = path.Base(path.Dir(r.URL.Path))
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		proxy.ServeHTTP(sw, r)
		post.status = sw.status
		rec.mu.Lock()
		rec.posts = append(rec.posts, post)
		rec.mu.Unlock()
	}))
	t.Cleanup(server.Close)
	rec.url = server.URL
	return rec
}

// decodeConfigPost decodes a config-state request body.
func decodeConfigPost(t *testing.T, body []byte) configPost {
	req := &api.PostConfigStateRequest{}
	if err := req.UnmarshalVT(body); err != nil {
		t.Errorf("decode config-state post: %v", err)
		return configPost{}
	}
	change := &sobject.SOConfigChange{}
	if err := change.UnmarshalVT(req.GetConfigChange()); err != nil {
		t.Errorf("decode posted config change: %v", err)
		return configPost{}
	}
	return configPost{changeType: change.GetChangeType(), seqno: change.GetConfigSeqno(), invites: req.GetInvites()}
}

// reset forgets the recorded posts.
func (r *configRecorder) reset() {
	r.mu.Lock()
	r.posts = nil
	r.mu.Unlock()
}

// expect checks that the posts to soID since the last reset are exactly one
// committed post of each change type in want, in order, and returns them.
func (r *configRecorder) expect(t *testing.T, op string, soID string, want ...sobject.SOConfigChangeType) []configPost {
	t.Helper()
	var posts []configPost
	r.mu.Lock()
	for _, p := range r.posts {
		if p.soID == soID {
			posts = append(posts, p)
		}
	}
	r.mu.Unlock()
	for _, p := range posts {
		t.Logf("%s: posted %v seqno %d, status %d", op, p.changeType, p.seqno, p.status)
	}
	if len(posts) != len(want) {
		t.Fatalf("%s: %d configuration posts, want %d", op, len(posts), len(want))
	}
	for i, p := range posts {
		if p.changeType != want[i] || p.status < 200 || p.status > 299 {
			t.Fatalf("%s: post %d is %v with status %d, want %v committed", op, i, p.changeType, p.status, want[i])
		}
	}
	return posts
}

// statusWriter records the status a handler writes.
type statusWriter struct {
	http.ResponseWriter
	// status is the written status.
	status int
}

// WriteHeader records status and writes it.
func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Flush flushes the underlying writer when it can.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
