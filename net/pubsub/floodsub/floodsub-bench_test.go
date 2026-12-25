package floodsub

import (
	"crypto/rand"
	"encoding/binary"
	"io"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/pubsub"
	"github.com/s4wave/spacewave/net/pubsub/util/pubmessage"
	"github.com/sirupsen/logrus"
)

// newBenchFloodSub builds a FloodSub that logs nothing.
func newBenchFloodSub(b *testing.B) *FloodSub {
	b.Helper()
	log := logrus.New()
	log.SetOutput(io.Discard)
	ps, err := NewFloodSub(b.Context(), logrus.NewEntry(log), nil, &Config{})
	if err != nil {
		b.Fatal(err)
	}
	return ps.(*FloodSub)
}

// newBenchMessage signs a publication on topic.
func newBenchMessage(b *testing.B) *peer.SignedMsg {
	// Sign with a fresh peer key.
	b.Helper()
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		b.Fatal(err)
	}
	msg, _, err := pubmessage.NewPubMessage("topic", key, hash.HashType_HashType_SHA256, make([]byte, 256))
	if err != nil {
		b.Fatal(err)
	}
	return msg
}

// BenchmarkDuplicatePublish measures receiving a copy of a message another
// peer already delivered, which a mesh of degree d does d-1 times per message.
func BenchmarkDuplicatePublish(b *testing.B) {
	// Deliver the message once so each measured copy is a duplicate.
	m := newBenchFloodSub(b)
	m.channels["topic"] = map[*subscription]struct{}{}
	s := &streamHandler{m: m, le: m.le, ctx: b.Context(), peerID: "previous"}
	msgs := []*peer.SignedMsg{newBenchMessage(b)}
	s.handlePublish(msgs)
	<-m.publishCh

	// Receive the duplicate.
	b.ReportAllocs()
	for b.Loop() {
		s.handlePublish(msgs)
	}
	if len(m.publishCh) != 0 {
		b.Fatal("duplicate was forwarded")
	}
}

// BenchmarkExecPublish measures selecting the peers one publication forwards
// to, which holds the router lock.
func BenchmarkExecPublish(b *testing.B) {
	for _, peers := range []int{8, 64} {
		b.Run("peers="+strconv.Itoa(peers), func(b *testing.B) {
			// Subscribe peers whose full queues drop each packet.
			m := newBenchFloodSub(b)
			m.peerChannels["topic"] = map[pubsub.PeerLinkTuple]struct{}{}
			for i := range peers {
				id := make([]byte, 38)
				binary.BigEndian.PutUint64(id[30:], uint64(i)+1)
				tpl := pubsub.PeerLinkTuple{PeerID: peer.ID(id), LinkID: uint64(i)}
				m.peers[tpl] = &streamHandler{tpl: tpl, le: m.le, ctx: b.Context(), packetCh: make(chan *Packet, 1)}
				m.peerChannels["topic"][tpl] = struct{}{}
			}
			pub := &publishChMsg{msg: newBenchMessage(b), channelID: "topic", origin: "origin"}

			// Forward the publication and take it off each queue.
			b.ReportAllocs()
			for b.Loop() {
				m.execPublish("previous", pub)
				for _, s := range m.peers {
					<-s.packetCh
				}
			}
		})
	}
}

// BenchmarkExpireSeen measures remembering one message and expiring another
// while the router remembers many, as it does at a steady message rate.
func BenchmarkExpireSeen(b *testing.B) {
	for _, n := range []int{1000, 100000} {
		b.Run("remembered="+strconv.Itoa(n), func(b *testing.B) {
			// Remember messages a millisecond apart.
			seen, now := newSeenMessages(), time.Now()
			i := 0
			for ; i < n; i++ {
				seen.add(strconv.Itoa(i), now.Add(time.Duration(i)*time.Millisecond))
			}

			// Add the next message and expire the oldest.
			b.ReportAllocs()
			for b.Loop() {
				at := now.Add(time.Duration(i) * time.Millisecond)
				seen.add(strconv.Itoa(i), at)
				seen.expire(at.Add(seenMessageTTL - time.Duration(n)*time.Millisecond))
				i++
			}
			if len(seen.deadlines) > n {
				b.Fatalf("remembered %d messages, want at most %d", len(seen.deadlines), n)
			}
		})
	}
}
