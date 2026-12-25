package floodsub

import (
	"crypto/rand"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/pubsub/util/pubmessage"
)

// TestSeenMessages checks expiry order, renewal and the next deadline.
func TestSeenMessages(t *testing.T) {
	// Remember two messages a second apart.
	s, start := newSeenMessages(), time.Now()
	later := start.Add(time.Second)
	if !s.add("a", start) || !s.add("b", later) || s.add("a", later) {
		t.Fatal("only a new message should be added")
	}

	// Expiring at the first deadline forgets only the first message.
	expired := start.Add(seenMessageTTL)
	if next := s.expire(expired); !next.Equal(later.Add(seenMessageTTL)) {
		t.Fatalf("next deadline = %v", next)
	}
	if s.has("a", expired) || !s.has("b", expired) {
		t.Fatal("expired the wrong message")
	}

	// A message added again before its old record is swept keeps its new deadline.
	renewed := later.Add(seenMessageTTL)
	if !s.add("b", renewed) {
		t.Fatal("expired message was still remembered")
	}
	if next := s.expire(renewed); !next.Equal(renewed.Add(seenMessageTTL)) {
		t.Fatalf("next deadline after renewal = %v", next)
	}
	if !s.has("b", renewed) {
		t.Fatal("sweeping the old record forgot the renewed message")
	}

	// Expiring the last record leaves nothing.
	if next := s.expire(renewed.Add(seenMessageTTL)); !next.IsZero() {
		t.Fatalf("empty set has deadline %v", next)
	}
	if len(s.deadlines) != 0 || len(s.queue) != 0 {
		t.Fatal("expired records were retained")
	}
}

// TestForgedMessageDoesNotSuppress checks that a message that fails
// verification is not remembered, so it cannot block the real one with the
// same message ID.
func TestForgedMessageDoesNotSuppress(t *testing.T) {
	// Sign a message and copy its signature onto another body.
	m := newTestFloodSub(t)
	m.channels["topic"] = map[*subscription]struct{}{}
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	msg, _, err := pubmessage.NewPubMessage("topic", key, hash.HashType_HashType_SHA256, []byte("real"))
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := pubmessage.NewPubMessage("topic", key, hash.HashType_HashType_SHA256, []byte("forged"))
	if err != nil {
		t.Fatal(err)
	}
	forged := msg.CloneVT()
	forged.Data = other.GetData()

	// Receive the forged message, then the real one twice.
	s := &streamHandler{m: m, le: m.le, ctx: t.Context(), peerID: "previous"}
	s.handlePublish([]*peer.SignedMsg{forged})
	if len(m.publishCh) != 0 {
		t.Fatal("forged message was forwarded")
	}
	s.handlePublish([]*peer.SignedMsg{msg, msg})
	if len(m.publishCh) != 1 {
		t.Fatalf("real message was forwarded %d times, want 1", len(m.publishCh))
	}
}
