package provider_spacewave_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/core/provider"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	provider_transfer "github.com/s4wave/spacewave/core/provider/transfer"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	"github.com/sirupsen/logrus"
)

// buildTestTransferSource creates a SpacewaveTransferSource backed by a
// ProviderAccount pointing at the given test server URL.
func buildTestTransferSource(t *testing.T, srvURL string) *provider_transfer.SpacewaveTransferSource {
	t.Helper()
	acc := provider_spacewave.NewTestProviderAccount(t, srvURL)
	return provider_transfer.NewSpacewaveTransferSource(acc, "spacewave", "test-account", nil)
}

// TestCloudTransferSource verifies that the spacewave transfer source reads
// the shared object list from the cloud API.
func TestCloudTransferSource(t *testing.T) {
	soListData, err := (&sobject.SharedObjectList{SharedObjects: []*sobject.SharedObjectListEntry{
		{
			Ref: &sobject.SharedObjectRef{
				ProviderResourceRef: &provider.ProviderResourceRef{Id: "so-1", ProviderAccountId: "test-account"},
				BlockStoreId:        "so-1",
			},
			Meta: &sobject.SharedObjectMeta{BodyType: "space"},
		},
		{
			Ref: &sobject.SharedObjectRef{
				ProviderResourceRef: &provider.ProviderResourceRef{Id: "so-2", ProviderId: "spacewave", ProviderAccountId: "test-account"},
				BlockStoreId:        "so-2",
			},
			Meta: &sobject.SharedObjectMeta{BodyType: "space"},
		},
	}}).MarshalVT()
	if err != nil {
		t.Fatalf("marshal SO list: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sobject/list") {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(soListData)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	src := buildTestTransferSource(t, srv.URL)

	list, err := src.GetSharedObjectList(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	entries := list.GetSharedObjects()
	if len(entries) != 2 {
		t.Fatalf("expected 2 shared objects, got %d", len(entries))
	}

	ids := make(map[string]bool)
	for _, e := range entries {
		prr := e.GetRef().GetProviderResourceRef()
		ids[prr.GetId()] = true
		if prr.GetProviderId() != "spacewave" {
			t.Fatalf("expected provider id filled in for %s, got %q", prr.GetId(), prr.GetProviderId())
		}
	}
	if !ids["so-1"] || !ids["so-2"] {
		t.Fatalf("expected so-1 and so-2, got %v", ids)
	}
}

// TestCloudTransferSourceEmptyList verifies empty SO list returns empty entries.
func TestCloudTransferSourceEmptyList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	src := buildTestTransferSource(t, srv.URL)

	list, err := src.GetSharedObjectList(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list.GetSharedObjects()) != 0 {
		t.Fatalf("expected 0 shared objects, got %d", len(list.GetSharedObjects()))
	}
}

// buildTestTransferTarget creates a SpacewaveTransferTarget backed by a
// ProviderAccount pointing at the given test server URL, and returns the
// account with it.
func buildTestTransferTarget(t *testing.T, srvURL string) (*provider_transfer.SpacewaveTransferTarget, *provider_spacewave.ProviderAccount) {
	t.Helper()
	acc := provider_spacewave.NewTestProviderAccount(t, srvURL)
	return provider_transfer.NewSpacewaveTransferTarget(acc, "spacewave", "test-account", nil), acc
}

// fakeCloud is a cloud with the transfer origin routes that holds at most one
// Space, test-so. It stores the origin of the write that last wrote the Space
// beside that write's head, serves the Space's state and config chain, and
// takes a guarded checkpoint only while the Space's head is the expected
// written head. A genesis config and an unguarded checkpoint, as a client
// without origins writes, store no origin. Any other writer's change moves
// the head, as the cloud's does.
type fakeCloud struct {
	// t reports requests the cloud does not serve.
	t *testing.T
	// recoveryPeer is the account's recovery keypair peer id.
	recoveryPeer string

	// mu guards the fields below.
	mu sync.Mutex
	// listed reports whether the cloud lists test-so.
	listed bool
	// originStatus, when non-zero, answers the origin read with that status.
	originStatus int
	// origin is the stored origin.
	origin []byte
	// writtenHead is the head after the write that stored origin.
	writtenHead []byte
	// head is the Space's current head.
	head []byte
	// heads counts the heads, naming each new one.
	heads int
	// state is the Space's state.
	state *sobject.SOState
	// configured reports whether the cloud took the Space's config.
	configured bool
	// created is the create-with-state request the cloud took.
	created *api.CreateWithStateRequest
	// checkpoints are the guarded checkpoint requests the cloud took.
	checkpoints []*api.PostCheckpointRequest
	// writes are the paths of the write requests, taken or refused.
	writes []string
}

// newFakeCloud builds a fakeCloud that lists nothing.
func newFakeCloud(t *testing.T) *fakeCloud {
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeCloud{t: t, recoveryPeer: pid.String()}
}

// nextHead moves the Space to a new head and returns it.
func (c *fakeCloud) nextHead() []byte {
	c.heads++
	c.head = []byte{byte(c.heads)}
	return c.head
}

// change applies another writer's change to the Space, moving its head.
func (c *fakeCloud) change() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextHead()
}

// fakeCloudView is a copy of what a fakeCloud holds and took.
type fakeCloudView struct {
	// created is the create-with-state request the cloud took.
	created *api.CreateWithStateRequest
	// state is the Space's state.
	state *sobject.SOState
	// writtenHead is the head after the last write that stored an origin.
	writtenHead []byte
	// checkpoints are the guarded checkpoint requests the cloud took.
	checkpoints []*api.PostCheckpointRequest
	// writes are the paths of the write requests, taken or refused.
	writes []string
}

// view returns a copy of what the cloud holds and took.
func (c *fakeCloud) view() fakeCloudView {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fakeCloudView{
		created:     c.created.CloneVT(),
		state:       c.state.CloneVT(),
		writtenHead: slices.Clone(c.writtenHead),
		checkpoints: slices.Clone(c.checkpoints),
		writes:      slices.Clone(c.writes),
	}
}

// setOriginStatus answers each later origin read with status, or with the
// stored origin when status is 0.
func (c *fakeCloud) setOriginStatus(status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.originStatus = status
}

// ServeHTTP serves the account, list, origin, state and write routes.
func (c *fakeCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var resp interface{ MarshalVT() ([]byte, error) }
	switch r.URL.Path {
	case "/api/account/state":
		resp = &api.AccountStateResponse{
			AccountId:          "test-account",
			EntityId:           "alice",
			SubscriptionStatus: s4wave_provider_spacewave.BillingStatus_BillingStatus_ACTIVE,
			Keypairs:           []*session.EntityKeypair{{PeerId: c.recoveryPeer}},
		}
	case "/api/sobject/list":
		list := &sobject.SharedObjectList{}
		if c.listed {
			list.SharedObjects = []*sobject.SharedObjectListEntry{{
				Ref: &sobject.SharedObjectRef{
					ProviderResourceRef: &provider.ProviderResourceRef{Id: "test-so", ProviderAccountId: "test-account"},
					BlockStoreId:        "test-so",
				},
				Meta: &sobject.SharedObjectMeta{BodyType: "space"},
			}}
		}
		resp = list
	case "/api/sobject/test-so/transfer-origin":
		if c.originStatus != 0 {
			w.WriteHeader(c.originStatus)
			return
		}
		resp = &api.GetTransferOriginResponse{
			TransferOrigin: c.origin,
			WrittenHead:    c.writtenHead,
			Unchanged:      len(c.writtenHead) != 0 && bytes.Equal(c.writtenHead, c.head),
		}
	case "/api/sobject/test-so/state":
		resp = &api.SOStateMessage{Content: &api.SOStateMessage_Snapshot{Snapshot: c.state}}
	case "/api/sobject/test-so/config-chain":
		chain := &sobject.SOConfigChainResponse{}
		if c.configured {
			chain.ConfigChanges = []*sobject.SOConfigChange{{}}
		}
		resp = chain
	case "/api/sobject/test-so/config-state":
		c.writes = append(c.writes, r.URL.Path)
		c.genesis(w, r)
		return
	case "/api/sobject/test-so/create-with-state":
		c.writes = append(c.writes, r.URL.Path)
		if c.listed {
			w.WriteHeader(http.StatusConflict)
			return
		}
		c.create(w, r)
		return
	case "/api/sobject/test-so/checkpoint":
		c.writes = append(c.writes, r.URL.Path)
		c.checkpoint(w, r)
		return
	default:
		c.t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	data, err := resp.MarshalVT()
	if err != nil {
		c.t.Error(err)
	}
	_, _ = w.Write(data)
}

// create lists the Space with the state and origin of a create-with-state.
func (c *fakeCloud) create(w http.ResponseWriter, r *http.Request) {
	// Decode the request's genesis.
	req := &api.CreateWithStateRequest{}
	config := &api.PostConfigStateRequest{}
	genesis := &sobject.SOConfigChange{}
	checkpoint := &api.PostCheckpointRequest{}
	body, err := io.ReadAll(r.Body)
	if err == nil {
		err = req.UnmarshalVT(body)
	}
	if err == nil {
		err = config.UnmarshalVT(req.GetConfigState())
	}
	if err == nil {
		err = genesis.UnmarshalVT(config.GetConfigChange())
	}
	if err == nil {
		err = checkpoint.UnmarshalVT(req.GetCheckpointState())
	}
	if err != nil {
		c.t.Error(err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	// Name the config by its genesis change, as the cloud's chain does.
	hash, err := sobject.HashSOConfigChange(genesis)
	if err != nil {
		c.t.Error(err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	cfg := genesis.GetConfig().CloneVT()
	cfg.ConfigChainHash = hash

	// List the Space with its state, and store the origin at the new head.
	c.listed, c.configured = true, true
	c.created = req
	c.state = &sobject.SOState{
		Config:     cfg,
		Checkpoint: checkpoint.GetCheckpoint(),
		KeyEpochs:  []*sobject.SOKeyEpoch{config.GetKeyEpoch()},
	}
	c.origin = req.GetTransferOrigin()
	c.writtenHead = c.nextHead()
}

// genesis takes the genesis config of a listed Space with no config, and
// refuses it with 409 on a configured Space.
func (c *fakeCloud) genesis(w http.ResponseWriter, r *http.Request) {
	// Decode the config and its genesis change.
	req := &api.PostConfigStateRequest{}
	change := &sobject.SOConfigChange{}
	body, err := io.ReadAll(r.Body)
	if err == nil {
		err = req.UnmarshalVT(body)
	}
	if err == nil {
		err = change.UnmarshalVT(req.GetConfigChange())
	}
	if err != nil {
		c.t.Error(err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	// Configure only an unconfigured Space.
	if !c.listed || c.configured {
		w.WriteHeader(http.StatusConflict)
		return
	}
	c.state = &sobject.SOState{Config: change.GetConfig(), KeyEpochs: []*sobject.SOKeyEpoch{req.GetKeyEpoch()}}
	c.configured = true
	c.nextHead()
}

// checkpoint takes a guarded checkpoint while the Space's head is the
// expected written head, and refuses it with 409 otherwise. It takes an
// unguarded checkpoint on any configured Space, storing no origin.
func (c *fakeCloud) checkpoint(w http.ResponseWriter, r *http.Request) {
	// Decode the request.
	req := &api.PostCheckpointRequest{}
	body, err := io.ReadAll(r.Body)
	if err == nil {
		err = req.UnmarshalVT(body)
	}
	if err != nil {
		c.t.Error(err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	// An unguarded checkpoint writes the Space with no origin.
	if len(req.GetExpectedWrittenHead()) == 0 && c.configured {
		c.state.Checkpoint = req.GetCheckpoint()
		c.origin, c.writtenHead = nil, nil
		c.nextHead()
		return
	}

	// A guarded one applies only at the expected written head.
	if !c.listed || !bytes.Equal(req.GetExpectedWrittenHead(), c.head) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	c.checkpoints = append(c.checkpoints, req)
	c.state.Checkpoint = req.GetCheckpoint()
	c.origin = req.GetTransferOrigin()
	c.writtenHead = c.nextHead()
}

// worldSource is a transfer source holding one Space, test-so, whose World
// is world.
type worldSource struct {
	// world is the Space's World.
	world *space_world.InnerState
}

// GetOrigin returns the source's origin.
func (s *worldSource) GetOrigin() *provider_transfer.TransferOrigin {
	return &provider_transfer.TransferOrigin{SourceProviderId: "local", SourceAccountId: "src"}
}

// LeavesSharedObjects reports false: the source holds no shared Space.
func (s *worldSource) LeavesSharedObjects() bool {
	return false
}

// GetSharedObjectList lists test-so.
func (s *worldSource) GetSharedObjectList(context.Context) (*sobject.SharedObjectList, error) {
	return &sobject.SharedObjectList{SharedObjects: []*sobject.SharedObjectListEntry{{
		Ref: &sobject.SharedObjectRef{
			ProviderResourceRef: &provider.ProviderResourceRef{Id: "test-so", ProviderId: "local", ProviderAccountId: "src"},
			BlockStoreId:        "test-so",
		},
		Meta: &sobject.SharedObjectMeta{BodyType: "space"},
	}}}, nil
}

// ReplaySharedObject returns the World.
func (s *worldSource) ReplaySharedObject(context.Context, *logrus.Entry, *sobject.SharedObjectRef) (*space_world.InnerState, func(), error) {
	return s.world.CloneVT(), func() {}, nil
}

// GetBlockStore fails: a run that copies blocks is not under test.
func (s *worldSource) GetBlockStore(context.Context, *sobject.SharedObjectRef) (block.StoreOps, func(), error) {
	return nil, nil, errors.New("worldSource copies no blocks")
}

// head returns the World's data and the source's origin at its head.
func (s *worldSource) head(t *testing.T) ([]byte, *provider_transfer.TransferOrigin) {
	data, err := s.world.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	at := s.GetOrigin()
	at.SourceHead = sum[:]
	return data, at
}

// editedWorld returns a World other than the empty one, as after an edit.
func editedWorld() *space_world.InnerState {
	return &space_world.InnerState{RetainedRoots: []*space_world.RetainedRoot{{Name: "edit"}}}
}

// recordCleanup records what a transfer deletes from its source.
type recordCleanup struct {
	// deleted are the deleted Space ids.
	deleted []string
	// source reports whether the source account, and with it its volume, was
	// deleted.
	source bool
}

// DeleteSharedObject records the delete.
func (c *recordCleanup) DeleteSharedObject(_ context.Context, soID string) error {
	c.deleted = append(c.deleted, soID)
	return nil
}

// DeleteSource records the delete of the source account, as the run's
// DeleteSource hook.
func (c *recordCleanup) DeleteSource(context.Context) error {
	c.source = true
	return nil
}

// migrate runs a Migrate from src to tgt and returns its phase and what it
// deleted from the source.
func migrate(t *testing.T, src *worldSource, tgt *provider_transfer.SpacewaveTransferTarget) (provider_transfer.TransferPhase, *recordCleanup) {
	t.Helper()
	cleanup := &recordCleanup{}
	le := logrus.NewEntry(logrus.New())
	xfer := provider_transfer.NewTransfer(le, provider_transfer.TransferMode_TransferMode_MIGRATE, src, tgt, nil, 1, 2, &provider_transfer.TransferOptions{Cleanup: cleanup, DeleteSource: cleanup.DeleteSource})
	if err := xfer.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	return xfer.GetState().GetPhase(), cleanup
}

// testSpaceRef is the reference the target adds test-so under.
func testSpaceRef() *sobject.SharedObjectRef {
	return &sobject.SharedObjectRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                "test-so",
			ProviderId:        "spacewave",
			ProviderAccountId: "test-account",
		},
		BlockStoreId: "test-so",
	}
}

// writeTestSpace adds test-so to tgt and writes data at origin at, as a run
// that moves it does.
func writeTestSpace(t *testing.T, tgt *provider_transfer.SpacewaveTransferTarget, data []byte, at *provider_transfer.TransferOrigin) {
	t.Helper()
	ctx := context.Background()
	space, err := tgt.AddSharedObject(ctx, testSpaceRef(), &sobject.SharedObjectMeta{BodyType: "space"}, at)
	if err != nil {
		t.Fatalf("AddSharedObject: %v", err)
	}
	if err := tgt.WriteSharedObjectState(ctx, logrus.NewEntry(logrus.New()), "test-so", nil, data, at, space); err != nil {
		t.Fatalf("WriteSharedObjectState: %v", err)
	}
}

// TestCloudTransferTarget checks that the cloud target creates a Space with
// its session-owned genesis, checkpoint and transfer origin in one request,
// reports it written at the origin's source head, and re-syncs it with a
// checkpoint guarded by the written head.
func TestCloudTransferTarget(t *testing.T) {
	// Target a fake cloud that lists nothing.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	cloud := newFakeCloud(t)
	srv := httptest.NewServer(cloud)
	defer srv.Close()
	tgt, acc := buildTestTransferTarget(t, srv.URL)
	if _, err := acc.GetAccountState(ctx); err != nil {
		t.Fatal(err)
	}
	src := &worldSource{world: &space_world.InnerState{}}
	data, at := src.head(t)

	// The target holds nothing, and adding the Space sends nothing.
	space, err := tgt.ReadSharedObject(ctx, le, "test-so", at)
	if err != nil || space.Holds != provider_transfer.TargetHoldsNothing {
		t.Fatalf("ReadSharedObject: %v, %v; want nothing", space, err)
	}
	space, err = tgt.AddSharedObject(ctx, testSpaceRef(), &sobject.SharedObjectMeta{BodyType: "space"}, at)
	if writes := cloud.view().writes; err != nil || space.Holds != provider_transfer.TargetHoldsArriving || len(writes) != 0 {
		t.Fatalf("AddSharedObject: %v, %v after %v; want arriving after nothing", space, err, writes)
	}

	// The write is one create-with-state request carrying the origin.
	if err := tgt.WriteSharedObjectState(ctx, le, "test-so", nil, data, at, space); err != nil {
		t.Fatal(err)
	}
	view := cloud.view()
	if len(view.writes) != 1 || view.created == nil {
		t.Fatalf("expected one create-with-state request, got %v", view.writes)
	}
	sent := &provider_transfer.TransferOrigin{}
	if err := sent.UnmarshalVT(view.created.GetTransferOrigin()); err != nil || !sent.EqualVT(at) {
		t.Fatalf("create-with-state carries origin %v, want %v", sent, at)
	}

	// Its genesis checkpoint names the Space, and its config names the
	// account's session as the only owner, with recovery sealed to the
	// account's keys.
	inner, err := view.state.GetCheckpoint().UnmarshalInner()
	if err != nil {
		t.Fatal(err)
	}
	if inner.GetHeight() != 0 || inner.GetSharedObjectId() != "test-so" {
		t.Fatalf("posted checkpoint is not the genesis: %+v", inner)
	}
	owners := view.state.GetConfig().GetParticipants()
	if len(owners) != 1 ||
		owners[0].GetPeerId() != acc.GetCurrentSessionPeerID().String() ||
		owners[0].GetEntityId() != "test-account" ||
		owners[0].GetUsername() != "alice" {
		t.Fatalf("genesis owners %v, want the account's session", owners)
	}
	config := &api.PostConfigStateRequest{}
	if err := config.UnmarshalVT(view.created.GetConfigState()); err != nil {
		t.Fatal(err)
	}
	if len(config.GetRecoveryEnvelopes()) != 1 {
		t.Fatalf("genesis has %d recovery envelopes, want one to the account", len(config.GetRecoveryEnvelopes()))
	}

	// The target reports the Space written at the origin's source head.
	space, err = tgt.ReadSharedObject(ctx, le, "test-so", at)
	if err != nil || space.Holds != provider_transfer.TargetHoldsWritten || !bytes.Equal(space.Head, at.GetSourceHead()) {
		t.Fatalf("ReadSharedObject: %v, %v; want written at the source head", space, err)
	}

	// A re-sync of a newer World posts a checkpoint guarded by the written
	// head, after which the target reports the newer head.
	src.world = editedWorld()
	data2, at2 := src.head(t)
	written := view.writtenHead
	if err := tgt.WriteSharedObjectState(ctx, le, "test-so", nil, data2, at2, space); err != nil {
		t.Fatalf("re-sync: %v", err)
	}
	if checkpoints := cloud.view().checkpoints; len(checkpoints) != 1 || !bytes.Equal(checkpoints[0].GetExpectedWrittenHead(), written) {
		t.Fatalf("re-sync posted %v, want one checkpoint guarded by %x", checkpoints, written)
	}
	space, err = tgt.ReadSharedObject(ctx, le, "test-so", at2)
	if err != nil || space.Holds != provider_transfer.TargetHoldsWritten || !bytes.Equal(space.Head, at2.GetSourceHead()) {
		t.Fatalf("ReadSharedObject after re-sync: %v, %v; want written at the new head", space, err)
	}
}

// TestCloudTransferTargetNoOrigin checks that a listed Space the cloud stores
// no origin for, answered with 404 or an empty origin, reads as the target
// without origins reads it: a Space with no config is arriving and takes a
// genesis config and checkpoint, and a configured Space that holds no World
// of the source's holds no origin, so a Migrate over it moves, writes and
// deletes nothing.
func TestCloudTransferTargetNoOrigin(t *testing.T) {
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	owner, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{http.StatusNotFound, 0} {
		// Target a fake cloud that lists the Space with no config and no
		// origin.
		cloud := newFakeCloud(t)
		cloud.listed = true
		cloud.setOriginStatus(status)
		srv := httptest.NewServer(cloud)
		tgt, acc := buildTestTransferTarget(t, srv.URL)
		if _, err := acc.GetAccountState(ctx); err != nil {
			srv.Close()
			t.Fatal(err)
		}
		src := &worldSource{world: &space_world.InnerState{}}
		data, at := src.head(t)

		// The Space is arriving, and the write posts its genesis config and
		// checkpoint.
		space, err := tgt.ReadSharedObject(ctx, le, "test-so", at)
		if err != nil || space.Holds != provider_transfer.TargetHoldsArriving {
			srv.Close()
			t.Fatalf("origin status %d, no config: ReadSharedObject %v, %v; want arriving", status, space, err)
		}
		if err := tgt.WriteSharedObjectState(ctx, le, "test-so", owner, data, at, space); err != nil {
			srv.Close()
			t.Fatalf("origin status %d, no config: WriteSharedObjectState: %v", status, err)
		}
		view := cloud.view()
		if !slices.Equal(view.writes, []string{"/api/sobject/test-so/config-state", "/api/sobject/test-so/checkpoint"}) || view.state.GetCheckpoint().SizeVT() == 0 {
			srv.Close()
			t.Fatalf("origin status %d, no config: cloud took %v; want the genesis config and checkpoint", status, view.writes)
		}

		// A configured Space with no World holds no origin, and a Migrate
		// moves, writes and deletes nothing.
		cloud.mu.Lock()
		cloud.state.Checkpoint = nil
		cloud.writes = nil
		cloud.mu.Unlock()
		space, err = tgt.ReadSharedObject(ctx, le, "test-so", at)
		if err != nil || space.Holds != provider_transfer.TargetHoldsNoOrigin {
			srv.Close()
			t.Fatalf("origin status %d, configured: ReadSharedObject %v, %v; want no origin", status, space, err)
		}
		phase, cleanup := migrate(t, src, tgt)
		writes := cloud.view().writes
		srv.Close()
		if phase != provider_transfer.TransferPhase_TransferPhase_NOT_MOVED || len(cleanup.deleted) != 0 || cleanup.source || len(writes) != 0 {
			t.Fatalf("origin status %d, configured: Migrate %s deleted %v, volume %v, wrote %v; want not moved, nothing deleted or written", status, phase, cleanup.deleted, cleanup.source, writes)
		}
	}
}

// TestCloudTransferTargetKeysClosed checks that a re-sync from a session of
// the account that holds no grant in the Space's key epoch, as after a
// sign-in made a new session, returns ErrTargetKeysClosed and posts nothing.
func TestCloudTransferTargetKeysClosed(t *testing.T) {
	// Write the Space from one session.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	cloud := newFakeCloud(t)
	srv := httptest.NewServer(cloud)
	defer srv.Close()
	first, _ := buildTestTransferTarget(t, srv.URL)
	src := &worldSource{world: &space_world.InnerState{}}
	data, at := src.head(t)
	writeTestSpace(t, first, data, at)

	// A second session reads the Space as written.
	second, acc := buildTestTransferTarget(t, srv.URL)
	if _, err := acc.GetAccountState(ctx); err != nil {
		t.Fatal(err)
	}
	space, err := second.ReadSharedObject(ctx, le, "test-so", at)
	if err != nil || space.Holds != provider_transfer.TargetHoldsWritten {
		t.Fatalf("ReadSharedObject: %v, %v; want written", space, err)
	}

	// Its re-sync cannot open the Space's keys and posts nothing.
	src.world = editedWorld()
	data2, at2 := src.head(t)
	err = second.WriteSharedObjectState(ctx, le, "test-so", nil, data2, at2, space)
	if !errors.Is(err, provider_transfer.ErrTargetKeysClosed) {
		t.Fatalf("re-sync from the second session: %v; want ErrTargetKeysClosed", err)
	}
	if checkpoints := cloud.view().checkpoints; len(checkpoints) != 0 {
		t.Fatalf("the cloud took %d checkpoints, want none", len(checkpoints))
	}
}

// TestCloudTransferTargetKeepsChangedSpace checks that once another writer
// changes a Space this source wrote, the target no longer reports it
// written, refuses a re-sync chosen before the change, and a Migrate moves
// and deletes nothing. A Migrate before the change, which deletes the source,
// shows that the test sees a delete.
func TestCloudTransferTargetKeepsChangedSpace(t *testing.T) {
	// Write the Space to a fake cloud.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	cloud := newFakeCloud(t)
	srv := httptest.NewServer(cloud)
	defer srv.Close()
	tgt, _ := buildTestTransferTarget(t, srv.URL)
	src := &worldSource{world: &space_world.InnerState{}}
	data, at := src.head(t)
	writeTestSpace(t, tgt, data, at)

	// Unchanged, the Space is written: a Migrate skips it and deletes it from
	// the source.
	phase, cleanup := migrate(t, src, tgt)
	if phase != provider_transfer.TransferPhase_TransferPhase_COMPLETE || len(cleanup.deleted) != 1 || !cleanup.source {
		t.Fatalf("Migrate of the unchanged Space: %s deleted %v; want complete, test-so deleted", phase, cleanup.deleted)
	}
	stale, err := tgt.ReadSharedObject(ctx, le, "test-so", at)
	if err != nil || stale.Holds != provider_transfer.TargetHoldsWritten {
		t.Fatalf("ReadSharedObject: %v, %v; want written", stale, err)
	}

	// Another writer changes the Space: the target reports it another's.
	cloud.change()
	space, err := tgt.ReadSharedObject(ctx, le, "test-so", at)
	if err != nil || space.Holds != provider_transfer.TargetHoldsOther {
		t.Fatalf("ReadSharedObject after a change: %v, %v; want another's", space, err)
	}

	// A re-sync chosen before the change is refused and changes nothing.
	before := cloud.view().state.GetCheckpoint()
	src.world = editedWorld()
	data2, at2 := src.head(t)
	if err := tgt.WriteSharedObjectState(ctx, le, "test-so", nil, data2, at2, stale); !errors.Is(err, provider_transfer.ErrTargetChanged) {
		t.Fatalf("stale re-sync: %v; want ErrTargetChanged", err)
	}
	if view := cloud.view(); len(view.checkpoints) != 0 || !view.state.GetCheckpoint().EqualVT(before) {
		t.Fatal("the cloud took a re-sync over the changed Space")
	}

	// A Migrate at either source head moves, writes and deletes nothing.
	writes := len(cloud.view().writes)
	for _, world := range []*space_world.InnerState{{}, editedWorld()} {
		src.world = world
		phase, cleanup = migrate(t, src, tgt)
		if phase != provider_transfer.TransferPhase_TransferPhase_NOT_MOVED || len(cleanup.deleted) != 0 || cleanup.source {
			t.Fatalf("Migrate of the changed Space: %s deleted %v, volume %v; want not moved, nothing deleted", phase, cleanup.deleted, cleanup.source)
		}
	}
	if n := len(cloud.view().writes); n != writes {
		t.Fatalf("Migrate of the changed Space wrote %d times, want none", n-writes)
	}

	// Another source's origin, and a Space only managers may read, are
	// another's too.
	other := at.CloneVT()
	other.SourceAccountId = "other"
	if space, err := tgt.ReadSharedObject(ctx, le, "test-so", other); err != nil || space.Holds != provider_transfer.TargetHoldsOther {
		t.Fatalf("ReadSharedObject for another source: %v, %v; want another's", space, err)
	}
	cloud.setOriginStatus(http.StatusForbidden)
	if space, err := tgt.ReadSharedObject(ctx, le, "test-so", at); err != nil || space.Holds != provider_transfer.TargetHoldsOther {
		t.Fatalf("ReadSharedObject without manage access: %v, %v; want another's", space, err)
	}
}

// TestCloudTransferTargetOriginOff checks that with the cloud origin
// switched off the target creates an unnamed Space under the name the cloud
// requires, then writes its genesis config and checkpoint, as before the
// cloud stored origins.
func TestCloudTransferTargetOriginOff(t *testing.T) {
	t.Setenv(provider_transfer.CloudOriginEnv, "off")

	// Record what the fake cloud receives.
	var createdID, createdName string
	var configPosted bool
	var postedCheckpoint []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/create"):
			createdID = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/sobject/"), "/create")
			req := &api.CreateSObjectRequest{}
			body, _ := io.ReadAll(r.Body)
			if err := req.UnmarshalVT(body); err != nil || req.GetDisplayName() == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			createdName = req.GetDisplayName()
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/sobject/test-so/config-state":
			configPosted = true
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/sobject/test-so/checkpoint":
			postedCheckpoint, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Create the shared object.
	tgt, _ := buildTestTransferTarget(t, srv.URL)
	meta := &sobject.SharedObjectMeta{BodyType: "space"}
	space, err := tgt.AddSharedObject(context.Background(), testSpaceRef(), meta, nil)
	if err != nil {
		t.Fatalf("AddSharedObject: %v", err)
	}
	if space.Holds != provider_transfer.TargetHoldsArriving {
		t.Fatalf("AddSharedObject: holds %v, want arriving", space.Holds)
	}
	if createdID != "test-so" || createdName != "Untitled Space" {
		t.Fatalf("created %q named %q, want test-so named Untitled Space", createdID, createdName)
	}

	// Write its state as a genesis owned by a new key.
	owner, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	le := logrus.NewEntry(logrus.New())
	if err := tgt.WriteSharedObjectState(context.Background(), le, "test-so", owner, []byte("world"), nil, space); err != nil {
		t.Fatal(err)
	}
	if !configPosted {
		t.Fatal("expected the genesis config to be posted")
	}

	// The posted checkpoint is the genesis checkpoint.
	req := &api.PostCheckpointRequest{}
	if err := req.UnmarshalVT(postedCheckpoint); err != nil {
		t.Fatalf("unmarshal posted checkpoint request: %v", err)
	}
	inner, err := req.GetCheckpoint().UnmarshalInner()
	if err != nil {
		t.Fatal(err)
	}
	if inner.GetHeight() != 0 || inner.GetSharedObjectId() != "test-so" {
		t.Fatalf("posted checkpoint is not the genesis: %+v", inner)
	}
}

// TestCloudTransferTargetOriginOffRefusesListedSpace checks that with the
// cloud origin switched off the target writes nothing over a Space the cloud
// already lists: a create the cloud refuses on a listed id returns
// sobject.ErrSharedObjectExists, and a genesis config on a Space that has one,
// as after a create the cloud took as a retry, returns ErrTargetChanged.
func TestCloudTransferTargetOriginOffRefusesListedSpace(t *testing.T) {
	t.Setenv(provider_transfer.CloudOriginEnv, "off")

	// Answer every create and config write with a conflict.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/create"), strings.HasSuffix(r.URL.Path, "/config-state"):
			w.WriteHeader(http.StatusConflict)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	tgt, _ := buildTestTransferTarget(t, srv.URL)

	// The create on a listed id is refused.
	meta := &sobject.SharedObjectMeta{BodyType: "space"}
	if _, err := tgt.AddSharedObject(context.Background(), testSpaceRef(), meta, nil); !errors.Is(err, sobject.ErrSharedObjectExists) {
		t.Fatalf("AddSharedObject: expected ErrSharedObjectExists, got %v", err)
	}

	// The genesis config on a configured Space is refused.
	owner, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	le := logrus.NewEntry(logrus.New())
	expect := &provider_transfer.TargetSpace{Holds: provider_transfer.TargetHoldsArriving}
	if err := tgt.WriteSharedObjectState(context.Background(), le, "test-so", owner, []byte("world"), nil, expect); !errors.Is(err, provider_transfer.ErrTargetChanged) {
		t.Fatalf("WriteSharedObjectState: expected ErrTargetChanged, got %v", err)
	}
}
