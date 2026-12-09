package sobject_sync

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/s4wave/spacewave/core/sobject"
	leanconformance "github.com/s4wave/spacewave/lean/conformance"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// leanSyncCase keeps one actual Go decision beside its projected oracle input.
type leanSyncCase struct {
	// name identifies the generated operation and seed.
	name string
	// request carries the model inputs as one JSON line.
	request []byte
	// expected contains the observable Go result fields.
	expected []byte
}

// leanSyncOracle skips optional conformance when no built oracle was supplied.
func leanSyncOracle(t testing.TB) string {
	t.Helper()
	return leanconformance.OraclePath(t)
}

// checkLeanSync compares actual Go observations with one oracle process.
func checkLeanSync(t *testing.T, oracle string, cases []leanSyncCase) {
	t.Helper()
	client, err := leanconformance.NewClient(oracle)
	if err != nil {
		t.Fatalf("start Lean sync oracle: %v", err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			t.Errorf("close Lean sync oracle: %v", err)
		}
	}()
	checkLeanSyncWithClient(t, client, cases)
	t.Logf("%d sync cases agree", len(cases))
}

// checkLeanSyncWithClient compares actual Go observations over one persistent
// oracle subprocess without spawning a process per fuzz iteration.
func checkLeanSyncWithClient(t *testing.T, client *leanconformance.Client, cases []leanSyncCase) {
	t.Helper()
	var actualParser, expectedParser fastjson.Parser
	for _, test := range cases {
		line, err := client.Call(test.request)
		if err != nil {
			t.Fatalf("%s: run Lean sync oracle: %v", test.name, err)
		}
		actual, err := actualParser.ParseBytes(line)
		if err != nil {
			t.Fatal(err)
		}
		expected, err := expectedParser.ParseBytes(test.expected)
		if err != nil {
			t.Fatal(err)
		}
		if actual.Get("error") != nil {
			t.Fatalf("%s oracle error: %.512s", test.name, line)
		}
		if difference := leanSyncDifference(actual, expected, "$"); difference != "" {
			t.Fatalf("%s differs at %s", test.name, difference)
		}
	}
}

// leanSyncDifference locates the first mismatched field without dumping a large history buffer.
func leanSyncDifference(actual, expected *fastjson.Value, path string) string {
	if actual == nil || actual.Type() != expected.Type() {
		return path
	}
	switch expected.Type() {
	case fastjson.TypeArray:
		left, right := actual.GetArray(), expected.GetArray()
		if len(left) != len(right) {
			return path + ".length"
		}
		for index, value := range right {
			if difference := leanSyncDifference(left[index], value, path+"["+strconv.Itoa(index)+"]"); difference != "" {
				return difference
			}
		}
	case fastjson.TypeObject:
		var difference string
		expected.GetObject().Visit(func(key []byte, value *fastjson.Value) {
			if difference == "" {
				difference = leanSyncDifference(actual.Get(string(key)), value, path+"."+string(key))
			}
		})
		return difference
	default:
		if !bytes.Equal(actual.MarshalTo(nil), expected.MarshalTo(nil)) {
			return path
		}
	}
	return ""
}

// TestLeanSyncAuthenticationConformance checks real participant roles and stream handshakes.
func TestLeanSyncAuthenticationConformance(t *testing.T) {
	oracle := leanSyncOracle(t)
	var cases []leanSyncCase
	for seed := range uint64(12) {
		cases = append(cases, leanSyncAuthenticationCases(t, seed)...)
	}
	checkLeanSync(t, oracle, cases)
}

// FuzzLeanSyncAuthentication varies signed identities, duplicate roles and challenged exchanges.
func FuzzLeanSyncAuthentication(f *testing.F) {
	f.Add(uint64(0))
	f.Add(uint64(17))
	client := leanconformance.Open(f)
	f.Fuzz(func(t *testing.T, seed uint64) {
		checkLeanSyncWithClient(t, client, leanSyncAuthenticationCases(t, seed))
	})
}

// leanSyncBool selects the arena's immutable Boolean value.
func leanSyncBool(arena *fastjson.Arena, value bool) *fastjson.Value {
	if value {
		return arena.NewTrue()
	}
	return arena.NewFalse()
}

// leanSyncParticipants projects enum codes and peer strings without validating held state.
func leanSyncParticipants(arena *fastjson.Arena, participants []*sobject.SOParticipantConfig) *fastjson.Value {
	result := arena.NewArray()
	for index, participant := range participants {
		value := arena.NewObject()
		value.Set("peer", arena.NewString(participant.GetPeerId()))
		value.Set("role", arena.NewNumberInt(int(participant.GetRole())))
		value.Set("entity", arena.NewString(participant.GetEntityId()))
		result.SetArrayItem(index, value)
	}
	return result
}

// leanSyncProof projects only key parsing, exact-transcript verification and signer derivation.
func leanSyncProof(arena *fastjson.Arena, transcript *SOSyncAuthTranscript, proof *peer.Signature) *fastjson.Value {

	// Check the condition before continuing.
	if proof == nil {
		return arena.NewNull()
	}
	var signer string
	var valid bool
	public, err := proof.ParsePubKey()

	// Abort if proof parsePubKey fails.
	if err == nil && public != nil {
		data, encodeErr := transcript.MarshalVT()
		if encodeErr == nil {
			verified, verifyErr := proof.VerifyWithPublic(authenticationContext, public, data)
			id, idErr := peer.IDFromPublicKey(public)
			signer, valid = id.String(), verified && verifyErr == nil && idErr == nil
		}
	}
	result := arena.NewObject()
	result.Set("signer", arena.NewString(signer))
	result.Set("valid", leanSyncBool(arena, valid))
	return result
}

// leanSyncAuthenticationCases exercises role scans and every handshake rejection boundary.
func leanSyncAuthenticationCases(t *testing.T, seed uint64) []leanSyncCase {

	// Mark the test helper.
	t.Helper()
	keys := []crypto.PrivKey{mustKeyPair(t), mustKeyPair(t), mustKeyPair(t)}
	ids := []string{mustPeerIDStr(t, keys[0]), mustPeerIDStr(t, keys[1]), mustPeerIDStr(t, keys[2])}
	rng := rand.New(rand.NewPCG(seed, 0x61757468))

	// Perform the action.
	var arena fastjson.Arena
	var cases []leanSyncCase
	for variant := range 50 {
		var participants []*sobject.SOParticipantConfig
		for range rng.IntN(12) {
			participants = append(participants, participantCfg(ids[rng.IntN(len(ids))], sobject.SOParticipantRole(rng.IntN(8)-2)))
		}
		configHash := []byte("held-head")
		if variant%5 == 0 {
			configHash = nil
		}
		localID, _ := peer.IDB58Decode(ids[rng.IntN(len(ids))])
		remoteID, _ := peer.IDB58Decode(ids[rng.IntN(len(ids))])
		state := &sobject.SOState{Config: &sobject.SharedObjectConfig{Participants: participants, ConfigChainHash: configHash}}
		sync := &SOSync{localObjectPeerID: localID}
		request, expected := arena.NewObject(), arena.NewObject()
		request.Set("op", arena.NewString("authorizeSync"))
		request.Set("participants", leanSyncParticipants(&arena, participants))
		request.Set("hash", arena.NewString(hex.EncodeToString(configHash)))
		request.Set("local", arena.NewString(localID.String()))
		request.Set("remote", arena.NewString(remoteID.String()))
		expected.Set("ok", leanSyncBool(&arena, sync.authorizeParticipants(state, remoteID) == nil))
		cases = append(cases, leanSyncCase{
			name:    "authorizeSync seed " + strconv.FormatUint(seed, 10) + " variant " + strconv.Itoa(variant),
			request: request.MarshalTo(nil), expected: expected.MarshalTo(nil),
		})
	}
	for variant := range 23 {
		cases = append(cases, leanSyncHandshake(t, seed, variant, keys, leanSyncHandshakeRun{})...)
	}
	return cases
}

// leanSyncHandshakeRun chooses the public stream owner or its authentication component.
type leanSyncHandshakeRun struct {
	// stream enters the full owner, which closes and joins data workers before returning.
	stream bool
	// deadlineFailure injects failure at the first or second SetDeadline
	// call. Zero permits both.
	deadlineFailure int
}

// leanSyncDeadlineStream observes the real deadline operations without altering packet behavior.
type leanSyncDeadlineStream struct {
	// authenticationStream observes packets over the real unbuffered transport.
	*authenticationStream
	// calls counts deadline operations before stream return.
	calls int
	// failAt identifies the injected primitive failure, or zero for healthy operations.
	failAt int
}

// SetDeadline injects a transport failure at the selected real startup boundary.
func (s *leanSyncDeadlineStream) SetDeadline(deadline time.Time) error {
	s.calls++
	if s.calls == s.failAt {
		return errors.New("injected stream deadline failure")
	}
	return s.authenticationStream.SetDeadline(deadline)
}

// TestLeanSyncStreamStartConformance compares full stream startup with the authentication composition.
func TestLeanSyncStreamStartConformance(t *testing.T) {
	oracle := leanSyncOracle(t)
	var cases []leanSyncCase
	for seed := range uint64(4) {
		cases = append(cases, leanSyncStreamStartCases(t, seed)...)
	}
	checkLeanSync(t, oracle, cases)
}

// FuzzLeanSyncStreamStart varies real signatures, transport directions and startup failures.
func FuzzLeanSyncStreamStart(f *testing.F) {
	f.Add(uint64(0))
	f.Add(uint64(17))
	client := leanconformance.Open(f)
	f.Fuzz(func(t *testing.T, seed uint64) {
		checkLeanSyncWithClient(t, client, leanSyncStreamStartCases(t, seed))
	})
}

// leanSyncStreamStartCases reuses the adversarial handshake corpus at the full stream boundary.
func leanSyncStreamStartCases(t *testing.T, seed uint64) []leanSyncCase {

	// Mark the test helper.
	t.Helper()
	keys := []crypto.PrivKey{mustKeyPair(t), mustKeyPair(t), mustKeyPair(t)}
	var cases []leanSyncCase
	for variant := range 23 {
		cases = append(cases, leanSyncHandshake(t, seed, variant, keys, leanSyncHandshakeRun{stream: true})...)
	}
	for failure := 1; failure <= 2; failure++ {
		cases = append(cases, leanSyncHandshake(t, seed, 0, keys, leanSyncHandshakeRun{stream: true, deadlineFailure: failure})...)
	}
	return cases
}

// leanSyncHandshake runs the selected owner against a challenged peer over an unbuffered transport.
func leanSyncHandshake(t *testing.T, seed uint64, variant int, keys []crypto.PrivKey, run leanSyncHandshakeRun) []leanSyncCase {

	// Mark the test helper.
	t.Helper()
	const objectID = "lean-sync-authentication"
	state := authenticationState(t, objectID, keys[0], keys[1])
	if variant == 14 {
		state.Config.ConfigChainHash = nil
	}
	if variant == 15 || variant == 20 {
		state.Config.Participants[0].Role = sobject.SOParticipantRole_SOParticipantRole_UNKNOWN
	}
	if variant == 16 {
		state.Config.Participants[1].Role = sobject.SOParticipantRole_SOParticipantRole_UNKNOWN
	}
	if variant == 17 {
		state.Config.Participants = append(state.Config.Participants, participantCfg(mustPeerIDStr(t, keys[1]), sobject.SOParticipantRole_SOParticipantRole_UNKNOWN))
	}

	// Observe admission. Variant 21 ignores admission, the model's
	// observer=false.
	var notification *bool
	var observer PeerObserver = admissionObserver(func(_ peer.ID, accepted bool) { notification = &accepted })
	if variant == 21 {
		observer = nopPeerObserver{}
	}
	sync := newObservedPeer(t, objectID, keys[0], state, observer)

	// Install adversarial held values after the initial signed checkpoint was built.
	if variant == 1 {
		sync.localObjectKey = nil
	}

	// Check the condition before continuing.
	if variant == 2 {
		sync.localObjectKey = keys[2]
	}
	localTransport, remoteTransport := peer.ID("transport-a"), peer.ID("transport-b")
	if variant == 22 {
		localTransport, remoteTransport = remoteTransport, localTransport
	}
	if variant == 3 {
		remoteTransport = localTransport
	}
	if variant == 4 {
		localTransport = ""
	}

	// Create ctx and cancel with context.WithTimeout.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	stop := context.AfterFunc(ctx, func() { left.Close(); right.Close() })
	defer stop()

	// Create the observed stream.
	observed := &authenticationStream{Conn: left, messages: make(chan *SOSyncMessage, 8)}
	remoteNonce := bytes.Repeat([]byte{byte(seed)}, authenticationNonceSize)
	if variant == 5 {
		remoteNonce = remoteNonce[:31]
	}
	var localNonce []byte

	// Track the produced proof and transcript across the remote side.
	var proof *peer.Signature
	var transcript *SOSyncAuthTranscript

	// Start the remote authentication side in a goroutine.
	remoteDone := make(chan error, 1)
	go func() {
		remoteDone <- func() error {

			// Create session with stream_packet.NewSession.
			session := stream_packet.NewSession(right, 64*1024)
			var challenge *SOSyncMessage
			if variant == 6 {
				challenge = &SOSyncMessage{}
				if err := session.RecvMsg(challenge); err != nil {
					return err
				}
				remoteNonce = bytes.Clone(challenge.GetChallenge().GetNonce())
				if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_Challenge{Challenge: &SOSyncChallenge{Nonce: remoteNonce}}}); err != nil {
					return err
				}
			} else {
				var err error
				challenge, err = exchangeMessage(session, remoteTransport < localTransport,
					&SOSyncMessage{Body: &SOSyncMessage_Challenge{Challenge: &SOSyncChallenge{Nonce: remoteNonce}}})
				if err != nil {
					return err
				}
			}
			localNonce = bytes.Clone(challenge.GetChallenge().GetNonce())
			if variant == 18 {
				return right.Close()
			}

			// Record transcript.
			transcript = &SOSyncAuthTranscript{
				SharedObjectId: objectID, SenderTransport: []byte(remoteTransport), ReceiverTransport: []byte(localTransport),
				SenderNonce: remoteNonce, ReceiverNonce: challenge.GetChallenge().GetNonce(),
			}
			signed := transcript.CloneVT()
			if variant == 8 {
				signed.SharedObjectId = "another-object"
			}
			if variant == 9 {
				signed.SenderTransport, signed.ReceiverTransport = signed.ReceiverTransport, signed.SenderTransport
				signed.SenderNonce, signed.ReceiverNonce = signed.ReceiverNonce, signed.SenderNonce
			}
			data, err := signed.MarshalVT()
			if err != nil {
				return err
			}

			// Record signContext and key.
			signContext, key := authenticationContext, keys[1]
			if variant == 10 {
				signContext = "another-context"
			}
			if variant == 13 {
				key = keys[2]
			}
			proof, err = peer.NewSignature(signContext, key, hash.RecommendedHashType, data, true)
			if err != nil {
				return err
			}
			if variant == 7 {
				proof = nil
			}

			// Abort on the error.
			if _, err := exchangeMessage(session, remoteTransport < localTransport, &SOSyncMessage{Body: &SOSyncMessage_Proof{Proof: proof}}); err != nil {
				return err
			}
			if variant == 19 {
				return right.Close()
			}
			authorization := &SOSyncMessage{Body: &SOSyncMessage_Authorization{Authorization: &SOSyncAuthorization{Accepted: variant != 11 && variant != 20}}}
			if variant == 12 {
				authorization = &SOSyncMessage{}
			}
			_, err = exchangeMessage(session, remoteTransport < localTransport, authorization)
			if err != nil || !run.stream {
				right.Close()
				return err
			}

			// A successful owner emits its initial head. Any
			// rejected startup closes instead. A refusing owner may
			// wait for a config suffix from this side, so bound the
			// read and close like a peer that has no newer config
			// to offer.
			_ = right.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			message := &SOSyncMessage{}
			err = session.RecvMsg(message)
			right.Close()
			return err
		}()
	}()
	var remote peer.ID

	// Run the local authentication side and wait for both to finish.
	var authErr error
	deadlines := &leanSyncDeadlineStream{authenticationStream: observed, failAt: run.deadlineFailure}
	if run.stream {
		_ = sync.runStream(ctx, gateLogger(), deadlines, SyncProtocolID, localTransport, remoteTransport)
	} else {
		remote, authErr = sync.authenticate(ctx, stream_packet.NewSession(observed, 64*1024), localTransport, remoteTransport)
	}
	left.Close()
	<-remoteDone
	if ctx.Err() != nil {
		t.Fatal("authentication scenario exceeded its deadline")
	}
	if !run.stream && variant == 0 && authErr != nil {
		t.Fatalf("valid authentication failed: %v", authErr)
	}

	// Perform the action.
	var arena fastjson.Arena
	input := arena.NewObject()
	input.Set("localTransport", arena.NewString(string(localTransport)))
	input.Set("remoteTransport", arena.NewString(string(remoteTransport)))

	// Set the input fields.
	input.Set("localPeer", arena.NewString(sync.localObjectPeerID.String()))
	keyPeer := arena.NewNull()
	if sync.localObjectKey != nil {
		id, err := peer.IDFromPrivateKey(sync.localObjectKey)
		if err == nil {
			keyPeer = arena.NewString(id.String())
		}
	}
	input.Set("keyPeer", keyPeer)
	for _, key := range []string{"nonceOK", "challengeOK", "signOK", "stateOK"} {
		input.Set(key, leanSyncBool(&arena, true))
	}

	// Set the input fields.
	input.Set("remoteNonceSize", arena.NewNumberInt(len(remoteNonce)))
	input.Set("noncesDistinct", leanSyncBool(&arena, !bytes.Equal(localNonce, remoteNonce)))
	input.Set("proofExchangeOK", leanSyncBool(&arena, variant != 18))
	input.Set("proof", leanSyncProof(&arena, transcript, proof))

	// Set the input fields.
	input.Set("participants", leanSyncParticipants(&arena, state.GetConfig().GetParticipants()))
	input.Set("hash", arena.NewString(hex.EncodeToString(state.GetConfig().GetConfigChainHash())))
	input.Set("authorizationOK", leanSyncBool(&arena, variant != 19))
	remoteAuthorization := arena.NewNull()
	if variant != 12 {
		remoteAuthorization = leanSyncBool(&arena, variant != 11 && variant != 20)
	}

	// Set the input fields.
	input.Set("remoteAuthorization", remoteAuthorization)
	input.Set("observer", leanSyncBool(&arena, variant != 21))
	request, expected, result := arena.NewObject(), arena.NewObject(), arena.NewObject()
	request.Set("op", arena.NewString("authenticateSync"))

	// Set the request fields.
	request.Set("input", input)
	result.Set("ok", leanSyncBool(&arena, authErr == nil))
	result.Set("remote", arena.NewString(remote.String()))
	admission := arena.NewNull()
	if notification != nil {
		admission = leanSyncBool(&arena, *notification)
	}

	// Set the result fields.
	result.Set("admission", admission)
	expected.Set("ok", leanSyncBool(&arena, authErr == nil))
	expected.Set("authentication", result)
	var dataSeen, authorizationSeen bool
	for len(observed.messages) != 0 {
		message := <-observed.messages
		if authorization := message.GetAuthorization(); authorization != nil {
			authorizationSeen = authorization.GetAccepted()
		}
		if message.GetChallenge() == nil && message.GetProof() == nil && message.GetAuthorization() == nil {
			if !run.stream {
				t.Fatal("authentication emitted a data frame")
			}
			if message.GetHead() == nil {
				t.Fatal("first stream data was not the pinned head")
			}
			if !authorizationSeen {
				t.Fatal("stream data preceded local admission")
			}
			dataSeen = true
		}
	}

	// Build name with strconv.FormatUint.
	name := "authenticateSync seed " + strconv.FormatUint(seed, 10) + " variant " + strconv.Itoa(variant)
	if run.stream {
		request.Set("op", arena.NewString("startSyncStream"))
		request.Set("deadlineOK", leanSyncBool(&arena, run.deadlineFailure != 1))
		request.Set("resetOK", leanSyncBool(&arena, run.deadlineFailure != 2))
		started := arena.NewObject()
		identity := arena.NewNull()
		if dataSeen {
			identity = arena.NewString(mustPeerIDStr(t, keys[1]))
		}
		started.Set("remote", identity)
		started.Set("admission", admission)
		started.Set("authAttempted", leanSyncBool(&arena, deadlines.calls > 0 && run.deadlineFailure != 1))
		started.Set("resetAttempted", leanSyncBool(&arena, deadlines.calls == 2))
		expected = arena.NewObject()
		expected.Set("ok", leanSyncBool(&arena, dataSeen))
		expected.Set("started", started)
		name = "startSyncStream " + name + " deadline failure " + strconv.Itoa(run.deadlineFailure)
	}
	cases := []leanSyncCase{{name: name, request: request.MarshalTo(nil), expected: expected.MarshalTo(nil)}}
	if transcript != nil {
		verifiedPeer, err := verifyParticipantProof(transcript, proof)
		request, expected := arena.NewObject(), arena.NewObject()
		request.Set("op", arena.NewString("verifySyncProof"))
		request.Set("proof", leanSyncProof(&arena, transcript, proof))
		expected.Set("ok", leanSyncBool(&arena, err == nil))
		identity := arena.NewNull()
		if err == nil {
			identity = arena.NewString(verifiedPeer.String())
		}
		expected.Set("remote", identity)
		cases = append(cases, leanSyncCase{name: "verifySyncProof " + name, request: request.MarshalTo(nil), expected: expected.MarshalTo(nil)})
	}
	return cases
}
