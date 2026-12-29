//go:build !js

package s4wave_frametrack_test

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	track_spacekeys "github.com/s4wave/spacewave/core/space/trackkeys"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/media/camera"
	core_frametrack "github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/media/track"
	track_relay "github.com/s4wave/spacewave/media/track/relay"
	track_server "github.com/s4wave/spacewave/media/track/server"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/s4wave/spacewave/net/transport/inproc"
	s4wave_frametrack "github.com/s4wave/spacewave/sdk/frametrack"
	"github.com/sirupsen/logrus"
)

// testSpaceID is the Space SharedObject ID the camera seals frames for.
const testSpaceID = "01m53bk6w4stp0d9mb0rp6kd7x"

// jpegMagic opens every JPEG picture the camera test pattern emits.
var jpegMagic = []byte{0xff, 0xd8}

// TestEncryptedCameraBlindRelay verifies that a camera sealing frames with
// its Space's epoch key reaches two authorized viewers through a relay that
// holds no key, that the relay sees only ciphertext, that the viewers follow
// an epoch rotation mid-stream, and that a 1-bit tamper is rejected.
func TestEncryptedCameraBlindRelay(t *testing.T) {
	// Start the camera, relay and two viewer Sessions on one network.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	netw := inproc.NewNetwork()
	camBus, camST, camKey := newSessionPeer(ctx, t, netw)
	relayBus, relayST, _ := newSessionPeer(ctx, t, netw)
	viewerBuses, viewerSTs, viewerKeys := make([]bus.Bus, 2), make([]*transport.SessionTransport, 2), make([]crypto.PrivKey, 2)
	for i := range 2 {
		viewerBuses[i], viewerSTs[i], viewerKeys[i] = newSessionPeer(ctx, t, netw)
	}

	// Grant epoch 1 of the Space to the camera owner and both viewers only.
	participants := []*sobject.SOParticipantConfig{
		{PeerId: camST.GetPeerID().String(), Role: sobject.SOParticipantRole_SOParticipantRole_OWNER},
		{PeerId: viewerSTs[0].GetPeerID().String(), Role: sobject.SOParticipantRole_SOParticipantRole_READER},
		{PeerId: viewerSTs[1].GetPeerID().String(), Role: sobject.SOParticipantRole_SOParticipantRole_READER},
	}
	states := ccontainer.NewCContainer[*sobject.SOState](nil)
	epochs := rotateEpoch(t, camKey, participants, nil)
	states.SetValue(&sobject.SOState{KeyEpochs: epochs})
	if epochs[0].FindGrant(relayST.GetPeerID().String()) != nil {
		t.Fatal("relay holds a grant of the Space key")
	}

	// Mount the Space for the camera's Session the way its provider would.
	engineRef := sobject.NewSharedObjectRef("local", "acct", testSpaceID, testSpaceID)
	camSpace := newSpaceHandle(ctx, states, camKey)
	releaseMount, err := camBus.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		// Answer only this Space's mount directive.
		dir, ok := di.GetDirective().(sobject.MountSharedObject)
		if !ok || !dir.MountSharedObjectRef().EqualVT(engineRef) {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]sobject.MountSharedObjectValue{camSpace}), nil)
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseMount()

	// Run the camera controller sealing its JPEG test pattern per frame.
	const cameraProto = protocol.ID("test/camera/encrypted/1")
	cfg := &camera.Config{ProtocolId: string(cameraProto), SpaceId: testSpaceID, FrameKeyEngineId: space.SpaceEngineId(engineRef)}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctrl, err := camera.NewFactory(camST.GetChildBus(), camera.WithKeyMounter(track_spacekeys.MountSpace)).Construct(ctx, cfg, controller.ConstructOpts{Logger: le})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = ctrl.Execute(ctx) }()

	// Relay the camera through a keyless relay whose tap inspects each frame.
	const relayProto = protocol.ID("test/camera/relay/1")
	tap := &relayTap{Source: track_relay.NewSource(le, relayBus, relayST.GetPeerID(), camST.GetPeerID(), cameraProto, 4)}
	admitAll := func(_ context.Context, _ bus.Bus, ms link.MountedStream) (stream.Stream, error) {
		return ms.GetStream(), nil
	}
	go func() {
		_ = track_server.Serve(ctx, le, relayST.GetChildBus(), admitAll, relayProto, tap, 4, nil)
	}()

	// Subscribe both viewers through the relay with their own Space keys.
	viewers := make([]*testViewer, 2)
	for i := range 2 {
		ring, stop, err := track_spacekeys.Start(ctx, newSpaceHandle(ctx, states, viewerKeys[i]))
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		viewers[i] = &testViewer{keys: &recordingKeys{KeyProvider: ring}, done: make(chan error, 1)}
		go viewers[i].run(ctx, viewerBuses[i], viewerSTs[i].GetPeerID(), relayST.GetPeerID(), relayProto)
	}

	// Wait for both viewers to decrypt frames of epoch 1.
	for _, v := range viewers {
		waitFor(ctx, t, "viewer frames at epoch 1", func() bool { return v.frames.Load() >= 5 })
	}

	// Rotate the Space key and wait until both viewers decrypt the new epoch.
	marks := []int64{viewers[0].frames.Load(), viewers[1].frames.Load()}
	epochs = rotateEpoch(t, camKey, participants, epochs)
	states.SetValue(&sobject.SOState{KeyEpochs: epochs})
	waitFor(ctx, t, "relayed epoch 2", func() bool { return tap.sawEpoch(2) })
	for i, v := range viewers {
		waitFor(ctx, t, "viewer frames at epoch 2", func() bool {
			return v.keys.requested(2) && v.frames.Load() >= marks[i]+5
		})
	}

	// Confirm the relay forwarded only sealed frames of the Space epochs.
	if err := tap.violation(); err != "" {
		t.Fatal(err)
	}
	if got := tap.epochs(); !slices.Equal(got, []uint64{1, 2}) {
		t.Fatalf("relayed epochs = %v, want [1 2]", got)
	}

	// Flip one bit of each relayed ciphertext and confirm both viewers reject it.
	tap.tamper.Store(true)
	for _, v := range viewers {
		select {
		case err := <-v.done:
			if err == nil || !strings.Contains(err.Error(), "message authentication failed") {
				t.Fatalf("viewer after tamper = %v, want authentication failure", err)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for viewers to reject the tampered frame")
		}
		if bad := v.badFrames.Load(); bad != 0 {
			t.Fatalf("viewer decoded %d frames that were not JPEG pictures", bad)
		}
	}
}

// rotateEpoch seals the Space key epoch after epochs to the readers in
// participants and returns epochs with it appended.
func rotateEpoch(t *testing.T, owner crypto.PrivKey, participants []*sobject.SOParticipantConfig, epochs []*sobject.SOKeyEpoch) []*sobject.SOKeyEpoch {
	// Seal a fresh key to every reader.
	t.Helper()
	var current uint64
	if len(epochs) != 0 {
		current = epochs[len(epochs)-1].GetEpoch()
	}
	_, epoch, err := sobject.RotateTransformKey(owner, testSpaceID, participants, current, 0)
	if err != nil {
		t.Fatal(err)
	}
	return append(slices.Clone(epochs), epoch)
}

// testViewer subscribes to the relay and counts decrypted pictures.
type testViewer struct {
	// keys records the epochs the viewer looked up.
	keys *recordingKeys
	// frames counts decrypted JPEG pictures.
	frames atomic.Int64
	// badFrames counts decrypted pictures that are not JPEG.
	badFrames atomic.Int64
	// done receives the subscription's result.
	done chan error
}

// run subscribes to the relay's track, requiring every frame be sealed.
func (v *testViewer) run(ctx context.Context, b bus.Bus, local, relay peer.ID, id protocol.ID) {
	dec := track.NewDecryptor(testSpaceID, v.keys).RequireEncrypted()
	v.done <- s4wave_frametrack.SubscribePictures(ctx, b, local, relay, id, 4, dec, func(stream.Stream) error { return nil }, func(pkt *core_frametrack.FramePacket) error {
		// Count each opened picture, noting any that is not a JPEG.
		if !bytes.HasPrefix(pkt.GetFrame().GetData(), jpegMagic) {
			v.badFrames.Add(1)
		}
		v.frames.Add(1)
		return nil
	})
}

// recordingKeys records the epochs a viewer's decryptor looks up.
type recordingKeys struct {
	track.KeyProvider
	// mtx guards seen.
	mtx sync.Mutex
	// seen holds each looked-up epoch.
	seen map[uint64]bool
}

// KeyForEpoch records epoch and returns its key.
func (r *recordingKeys) KeyForEpoch(ctx context.Context, epoch uint64) ([]byte, error) {
	// Record the lookup.
	r.mtx.Lock()
	if r.seen == nil {
		r.seen = make(map[uint64]bool)
	}
	r.seen[epoch] = true
	r.mtx.Unlock()

	// Return the key from the viewer's keyring.
	return r.KeyProvider.KeyForEpoch(ctx, epoch)
}

// requested reports whether the decryptor looked up epoch.
func (r *recordingKeys) requested(epoch uint64) bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.seen[epoch]
}

// relayTap wraps the relay's upstream source, checking that every frame it
// forwards is sealed and flipping one bit of each frame when tamper is set.
type relayTap struct {
	*track_relay.Source
	// tamper flips one ciphertext bit in each forwarded frame.
	tamper atomic.Bool
	// mtx guards seen and bad.
	mtx sync.Mutex
	// seen holds each key epoch of a forwarded group header.
	seen map[uint64]bool
	// bad describes the first plaintext frame forwarded.
	bad string
}

// ReadFrame forwards the next relayed frame after inspecting it.
func (r *relayTap) ReadFrame(ctx context.Context) (*track.GroupHeader, *track.Frame, error) {
	// Read the frame the relay received from the camera.
	hdr, fr, err := r.Source.ReadFrame(ctx)
	if err != nil {
		return hdr, fr, err
	}

	// Record the header's epoch and any frame that is not sealed.
	r.mtx.Lock()
	if r.seen == nil {
		r.seen = make(map[uint64]bool)
	}
	if hdr != nil {
		r.seen[hdr.GetKeyEpoch()] = true
		if hdr.GetKeyEpoch() == 0 && r.bad == "" {
			r.bad = "relay forwarded an unencrypted group"
		}
	}
	if bytes.HasPrefix(fr.GetData(), jpegMagic) && r.bad == "" {
		r.bad = "relay forwarded a JPEG plaintext frame"
	}
	r.mtx.Unlock()

	// Flip the low bit of the first ciphertext byte of a copy when tampering.
	if r.tamper.Load() && len(fr.GetData()) != 0 {
		fr = fr.CloneVT()
		fr.Data[0] ^= 1
	}
	return hdr, fr, nil
}

// sawEpoch reports whether a forwarded group header carried epoch.
func (r *relayTap) sawEpoch(epoch uint64) bool {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.seen[epoch]
}

// epochs returns the sorted key epochs of the forwarded group headers.
func (r *relayTap) epochs() []uint64 {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return slices.Sorted(maps.Keys(r.seen))
}

// violation returns the first forwarded plaintext frame, or empty.
func (r *relayTap) violation() string {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.bad
}

// spaceHandle is a mounted Space SharedObject whose SOHost follows a shared
// state container, as each participant's provider holds its own host.
type spaceHandle struct {
	sobject.SharedObject
	// host holds the Space state.
	host *sobject.SOHost
	// privKey is the local participant key.
	privKey crypto.PrivKey
}

// newSpaceHandle builds a spaceHandle for privKey over states.
func newSpaceHandle(ctx context.Context, states *ccontainer.CContainer[*sobject.SOState], privKey crypto.PrivKey) *spaceHandle {
	watch := func(context.Context, string, func()) (ccontainer.Watchable[*sobject.SOState], func(), error) {
		return states, func() {}, nil
	}
	return &spaceHandle{host: sobject.NewSOHost(ctx, watch, nil, testSpaceID), privKey: privKey}
}

// GetPeerID returns the local participant peer ID.
func (h *spaceHandle) GetPeerID() peer.ID {
	id, _ := peer.IDFromPrivateKey(h.privKey)
	return id
}

// GetSOHost returns the host holding the Space state.
func (h *spaceHandle) GetSOHost() *sobject.SOHost { return h.host }

// GetPrivKey returns the local participant key.
func (h *spaceHandle) GetPrivKey() crypto.PrivKey { return h.privKey }

// newSessionPeer starts a SessionTransport on netw admitting every peer to
// its Space streams, and returns its bus, transport and key.
func newSessionPeer(ctx context.Context, t *testing.T, netw *inproc.Network) (bus.Bus, *transport.SessionTransport, crypto.PrivKey) {
	// Build the Session's bus and key.
	t.Helper()
	le := logrus.NewEntry(logrus.New())
	b, _, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	privKey, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}

	// Start the transport on the shared in-process network.
	allow := func(context.Context, peer.ID) error { return nil }
	st, err := transport.NewSessionTransport(
		le, b, privKey, "", "",
		transport.WithPeerAuthorizer(allow),
		transport.WithSpaceAuthorizer(func(context.Context, string, peer.ID) error { return nil }),
		transport.WithInprocNetwork(netw),
	)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = st.Execute(ctx) }()
	if err := st.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	return b, st, privKey
}

// waitFor polls cond until it holds, failing the test when ctx ends.
func waitFor(ctx context.Context, t *testing.T, what string, cond func() bool) {
	t.Helper()
	for !cond() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
