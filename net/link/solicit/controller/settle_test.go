package link_solicit_controller

import (
	"context"
	"slices"
	"testing"

	link_solicit "github.com/s4wave/spacewave/net/link/solicit"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
)

// settleHandler records the last settlement reported to a resolver.
type settleHandler struct {
	*testResolverHandler
	// idle is the last reported state.
	idle bool
}

// MarkIdle records the reported state.
func (h *settleHandler) MarkIdle(idle bool) { h.idle = idle }

// settleFixture is a controller with one negotiating link and two offers: a,
// which two remote incarnations match, and b, which one matches.
type settleFixture struct {
	c    *Controller
	ls   *linkState
	a, b *settleHandler
	// pairsA and pairsB are the suppression keys of each offer's pairs.
	pairsA, pairsB []string
}

// newSettleFixture builds the fixture with every pair pending.
func newSettleFixture(t *testing.T) *settleFixture {
	// Register the two offers.
	c := newTestSolicitController(t)
	f := &settleFixture{
		c:  c,
		ls: newTestLinkState("local", "remote"),
		a:  &settleHandler{testResolverHandler: newTestResolverHandler()},
		b:  &settleHandler{testResolverHandler: newTestResolverHandler()},
	}
	for name, handler := range map[string]*settleHandler{"a": f.a, "b": f.b} {
		c.solicitations[&solicitState{
			dir:         link_solicit.NewSolicitProtocol(protocol.ID("test/"+name), nil, "", 0),
			handler:     handler,
			ctx:         context.Background(),
			incarnation: []byte("local-" + name),
		}] = struct{}{}
	}

	// Match a with two remote incarnations and b with one.
	f.ls.controlStreams = 1
	f.ls.localExchange = c.computeExchange(f.ls, c.getSolicitationOffers(f.ls.ml))
	remote := cloneSolicitationExchange(f.ls.localExchange)
	hashA := link_solicit.ComputeProtocolHash(f.ls.sessionID, "test/a", nil)
	for i, offer := range remote.offers {
		remote.offers[i].incarnation = []byte("remote-1")
		if slices.Equal(offer.hash, hashA) {
			remote.offers = append(remote.offers, solicitationOffer{hash: hashA, incarnation: []byte("remote-2")})
		}
	}
	remote.offers = cloneSolicitationOffers(remote.offers)
	f.ls.remoteExchange = remote
	for _, match := range findSolicitationMatches(f.ls.localExchange, remote) {
		key := encodeSolicitationMatch(f.ls, match)
		f.ls.matched[key] = false
		if slices.Equal(match.hash, hashA) {
			f.pairsA = append(f.pairsA, key)
		} else {
			f.pairsB = append(f.pairsB, key)
		}
	}
	if len(f.pairsA) != 2 || len(f.pairsB) != 1 {
		t.Fatalf("fixture matched %d and %d pairs, want 2 and 1", len(f.pairsA), len(f.pairsB))
	}
	c.links[f.ls.ml.GetLinkUUID()] = f.ls
	return f
}

// TestReportSettled checks which offers settle in each state of a link.
func TestReportSettled(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *settleFixture)
		a, b  bool
	}{
		{"no links", func(f *settleFixture) { clear(f.c.links) }, true, true},
		{"control stream not started", func(f *settleFixture) { f.ls.controlStreams = 0 }, false, false},
		{"control stream ended", func(f *settleFixture) {
			f.ls.controlStreams, f.ls.controlEnded = 0, true
		}, true, true},
		{"no remote exchange", func(f *settleFixture) { f.ls.remoteExchange = nil }, false, false},
		{"unacknowledged exchange", func(f *settleFixture) {
			f.ls.localExchange.generation++
			f.ls.matched[f.pairsB[0]] = true
		}, false, false},
		{"all pairs pending", func(*settleFixture) {}, false, false},
		{"one of two pairs delivered", func(f *settleFixture) {
			f.ls.matched[f.pairsA[0]] = true
			f.ls.matched[f.pairsB[0]] = true
		}, false, true},
		{"unrecorded pair", func(f *settleFixture) {
			f.ls.matched[f.pairsA[0]], f.ls.matched[f.pairsA[1]] = true, true
			delete(f.ls.matched, f.pairsB[0])
		}, true, false},
		{"unmatched offers", func(f *settleFixture) { f.ls.remoteExchange.offers = nil }, true, true},
		{"offers not yet sent", func(f *settleFixture) { f.ls.localExchange.offers = nil }, false, false},
		{"offers beyond the hash limit", func(f *settleFixture) {
			f.c.maxHashes = 0
			f.ls.localExchange.offers = nil
		}, true, true},
		{"legacy peer", func(f *settleFixture) {
			hashA := link_solicit.ComputeProtocolHash(f.ls.sessionID, "test/a", nil)
			f.ls.remoteExchange = legacySolicitationExchange([][]byte{hashA})
		}, false, true},
		{"worse of two links", func(f *settleFixture) {
			for _, key := range slices.Concat(f.pairsA, f.pairsB) {
				f.ls.matched[key] = true
			}
			pending := newTestLinkState("local", "other")
			pending.controlStreams = 1
			f.c.links[2] = pending
		}, false, false},
		{"other peer's link", func(f *settleFixture) {
			for ss := range f.c.solicitations {
				ss.dir = link_solicit.NewSolicitProtocol(ss.dir.SolicitProtocolID(), nil, peer.ID("absent"), 0)
			}
		}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t)
			tc.setup(f)
			f.c.reportSettled()
			if f.a.idle != tc.a || f.b.idle != tc.b {
				t.Fatalf("settled a=%v b=%v, want a=%v b=%v", f.a.idle, f.b.idle, tc.a, tc.b)
			}
		})
	}
}
