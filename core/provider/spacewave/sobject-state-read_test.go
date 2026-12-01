package provider_spacewave

import (
	"bytes"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_stateindex "github.com/s4wave/spacewave/core/sobject/stateindex"
)

// stateReadServer serves one large state: whole, as its index, and in pieces
// of at most a quarter MiB per response.
type stateReadServer struct {
	// t fails the test on a malformed request.
	t *testing.T
	// state is the served state.
	state *sobject.SOState
	// index indexes state.
	index *sobject_stateindex.Index
	// conflicts is the number of pieces requests to refuse as changed.
	conflicts int
	// corrupt flips a byte of every answered range when set.
	corrupt bool
	// pieceRequests counts the pieces requests answered.
	pieceRequests int
}

// ServeHTTP answers the state read and the state pieces read.
func (s *stateReadServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/sobject/so-large/state":
		// Answer the index to a paged read and the whole state otherwise.
		msg := &api.SOStateMessage{Seqno: 9, Content: &api.SOStateMessage_Snapshot{Snapshot: s.state}}
		if r.URL.Query().Get("paged") == "1" {
			root := s.index.Root()
			msg.Content = &api.SOStateMessage_Index{Index: &api.SOStateIndex{Root: root[:], Invites: s.state.GetInvites()}}
		}
		s.write(w, msg)
	case r.Method == http.MethodPost && r.URL.Path == "/api/sobject/so-large/state-pieces":
		s.pieces(w, r)
	default:
		s.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// pieces answers a state pieces request in request order up to a quarter MiB.
func (s *stateReadServer) pieces(w http.ResponseWriter, r *http.Request) {
	// Parse the request, refusing it as changed while conflicts remain.
	body, err := io.ReadAll(r.Body)
	req := &api.SOStatePiecesRequest{}
	if err == nil {
		err = req.UnmarshalVT(body)
	}
	if err != nil {
		s.t.Errorf("state pieces request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if s.conflicts > 0 {
		s.conflicts--
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"state_changed","message":"Shared object state changed"}`))
		return
	}
	s.pieceRequests++

	// Answer the ranges in order until the response is full.
	resp := &api.SOStatePiecesResponse{}
	budget := 256 << 10
	for _, rg := range req.GetRanges() {
		data, ok, err := s.index.Get(sobject_stateindex.Hash(rg.GetHash()))
		if err != nil || !ok {
			s.t.Errorf("state pieces request names an unknown piece: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		end := rg.GetOffset() + min(uint64(len(data))-rg.GetOffset(), uint64(budget))
		part := slices.Clone(data[rg.GetOffset():end])
		if s.corrupt && len(part) != 0 {
			part[0] ^= 1
		}
		resp.Pieces = append(resp.Pieces, &api.SOStatePiece{Hash: rg.GetHash(), TotalSize: uint64(len(data)), Offset: rg.GetOffset(), Data: part})
		if budget -= len(part); budget <= 0 {
			break
		}
	}
	s.write(w, resp)
}

// write encodes msg as the response.
func (s *stateReadServer) write(w http.ResponseWriter, msg interface{ MarshalVT() ([]byte, error) }) {
	data, err := msg.MarshalVT()
	if err != nil {
		s.t.Error(err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data)
}

// largeState returns a state of about 12 MiB, past the response body limit:
// a 6 MiB checkpoint, which spans many responses, and 96 operations of 64 KiB.
func largeState(t *testing.T) *sobject.SOState {
	t.Helper()
	state := &sobject.SOState{
		Config:     &sobject.SharedObjectConfig{ConfigChainSeqno: 1},
		Checkpoint: &sobject.SOCheckpoint{Inner: testRandomBytes(t, 6<<20)},
		Invites:    []*sobject.SOInvite{{InviteId: "invite-a"}},
	}
	for range 96 {
		state.Ops = append(state.Ops, &sobject.SOOperation{Inner: testRandomBytes(t, 64<<10)})
	}
	slices.SortFunc(state.Ops, func(a, b *sobject.SOOperation) int { return bytes.Compare(a.Hash(), b.Hash()) })
	return state
}

// testRandomBytes returns n random bytes.
func testRandomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// TestReadSOStatePaged checks that a state past the response body limit reads
// in pieces and assembles exactly, with the index's invites, while the
// whole-snapshot read of it is refused; that a state that changed during the
// read is read again; and that a piece that does not match its hash is
// refused.
func TestReadSOStatePaged(t *testing.T) {
	// Serve a state past the body limit.
	state := largeState(t)
	if state.SizeVT() <= maxResponseBodySize {
		t.Fatalf("state is %d bytes, want more than %d", state.SizeVT(), maxResponseBodySize)
	}
	index, err := sobject_stateindex.Build("so-large", state)
	if err != nil {
		t.Fatal(err)
	}
	ss := &stateReadServer{t: t, state: state, index: index, conflicts: stateReadAttempts - 1}
	srv := httptest.NewServer(ss)
	defer srv.Close()
	priv, pid := generateTestKeypair(t)
	cli := NewSessionClient(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, priv, pid.String())
	ctx := t.Context()

	// The whole-snapshot read is refused at the body limit.
	if _, err := cli.GetSOState(ctx, "so-large", 0, SeedReasonColdSeed); err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("whole-snapshot read past the body limit: %v", err)
	}

	// The paged read survives a state that changed during the read, and
	// assembles the state with its invites.
	msg, err := cli.ReadSOState(ctx, "so-large", 0, SeedReasonColdSeed)
	if err != nil {
		t.Fatal(err)
	}
	if !msg.GetSnapshot().EqualVT(state) || msg.GetSeqno() != 9 {
		t.Fatal("paged read differs from the served state")
	}
	if ss.pieceRequests < 2 {
		t.Fatalf("paged read took %d pieces requests, want several", ss.pieceRequests)
	}

	// A state that keeps changing fails the read.
	ss.conflicts = stateReadAttempts
	if _, err := cli.ReadSOState(ctx, "so-large", 0, SeedReasonColdSeed); !IsCloudErrorStatus(err, http.StatusConflict) {
		t.Fatalf("read of a changing state: %v", err)
	}

	// A piece that does not match its hash is refused.
	ss.corrupt = true
	if _, err := cli.ReadSOState(ctx, "so-large", 0, SeedReasonColdSeed); err == nil || IsCloudErrorStatus(err, http.StatusConflict) {
		t.Fatalf("read of corrupt pieces: %v", err)
	} else if !strings.Contains(err.Error(), "read so state pieces") {
		t.Fatalf("read of corrupt pieces failed outside the pieces read: %v", err)
	}
}
