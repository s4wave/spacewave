package link_solicit_controller

import (
	"bytes"
	"testing"

	"github.com/s4wave/spacewave/net/link"
	link_solicit "github.com/s4wave/spacewave/net/link/solicit"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
)

// TestEvaluateMatchesPrefersHigherRankedLink checks that a pair first matched
// on a relayed link opens there, and the same incarnated pair on a
// higher-ranked link arriving ready afterwards opens exactly once on that
// link while the relayed link resolves its pending pair without opening.
func TestEvaluateMatchesPrefersHigherRankedLink(t *testing.T) {
	// Register one solicitation shared by a relayed and a LAN link.
	c := newTestSolicitController(t)
	relayed := newTestLinkState(peer.ID("a"), peer.ID("b"))
	lan := newTestLinkState(peer.ID("a"), peer.ID("b"))
	relayed.ml.(*testMountedLink).pathClass = link.PathRelay
	lan.ml.(*testMountedLink).pathClass = link.PathLAN
	lan.ml.(*testMountedLink).uuid = 2
	lan.ml.(*testMountedLink).openCh = make(chan protocol.ID, 4)

	// Describe one incarnated offer pair both links can carry.
	handler := newTestResolverHandler()
	entry := link_solicit.SolicitEntry{
		ProtocolID: protocol.ID("test/prefer"),
		Context:    []byte("ctx"),
	}
	hash := link_solicit.ComputeProtocolHash(relayed.sessionID, entry.ProtocolID, entry.Context)
	localIncarnation := bytes.Repeat([]byte{1}, solicitationIncarnationSize)
	remoteIncarnation := bytes.Repeat([]byte{2}, solicitationIncarnationSize)
	ss := &solicitState{
		ctx:         t.Context(),
		dir:         link_solicit.NewSolicitProtocol(entry.ProtocolID, entry.Context, "", 0),
		handler:     handler,
		incarnation: localIncarnation,
	}
	local := incarnatedSolicitationExchange(hash, localIncarnation, 2, 3)
	remote := incarnatedSolicitationExchange(hash, remoteIncarnation, 3, 2)

	// Register the relayed link ready and the offer with the controller.
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		c.solicitations[ss] = struct{}{}
		c.links[relayed.ml.GetLinkUUID()] = relayed
		relayed.localExchange = local
		relayed.remoteExchange = remote
		relayed.controlStreams = 1
		broadcast()
	})

	// With no better link ready, the pair opens on the relayed link.
	c.evaluateMatches(t.Context(), relayed, local, remote)
	recvTestValue(t, relayed.ml.(*testMountedLink).openCh, "relayed open")

	// The higher-ranked link completes its exchange: its pair opens there
	// and the relayed link's pending open is retired without a stream.
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		c.links[lan.ml.GetLinkUUID()] = lan
		lan.localExchange = local
		lan.remoteExchange = remote
		lan.controlStreams = 1
		broadcast()
	})
	c.evaluateMatches(t.Context(), lan, local, remote)
	recvTestValue(t, lan.ml.(*testMountedLink).openCh, "lan open")
	assertNoTestValue(t, relayed.ml.(*testMountedLink).openCh, "second relayed open")

	// The relayed pair resolved without waiting for its stream.
	relayedKey := encodeSolicitationMatch(relayed, solicitationMatch{
		hash:              hash,
		localIncarnation:  localIncarnation,
		remoteIncarnation: remoteIncarnation,
		incarnated:        true,
	})
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if !relayed.matched[relayedKey] {
			t.Fatal("relayed link left its outranked pair unresolved")
		}
	})
}

// TestEvaluateMatchesSuppressesWorseLinkAfterBetterLinkReady checks that a
// lower-ranked link completing its exchange after a higher-ranked one never
// opens the pair the better link already carries.
func TestEvaluateMatchesSuppressesWorseLinkAfterBetterLinkReady(t *testing.T) {
	// Register one solicitation with the LAN link already ready.
	c := newTestSolicitController(t)
	lan := newTestLinkState(peer.ID("a"), peer.ID("b"))
	relayed := newTestLinkState(peer.ID("a"), peer.ID("b"))
	lan.ml.(*testMountedLink).pathClass = link.PathLAN
	lan.ml.(*testMountedLink).uuid = 2
	lan.ml.(*testMountedLink).openCh = make(chan protocol.ID, 4)
	relayed.ml.(*testMountedLink).pathClass = link.PathRelay

	// Describe one incarnated offer pair.
	handler := newTestResolverHandler()
	entry := link_solicit.SolicitEntry{
		ProtocolID: protocol.ID("test/suppress"),
		Context:    []byte("ctx"),
	}
	hash := link_solicit.ComputeProtocolHash(relayed.sessionID, entry.ProtocolID, entry.Context)
	localIncarnation := bytes.Repeat([]byte{1}, solicitationIncarnationSize)
	remoteIncarnation := bytes.Repeat([]byte{2}, solicitationIncarnationSize)
	ss := &solicitState{
		ctx:         t.Context(),
		dir:         link_solicit.NewSolicitProtocol(entry.ProtocolID, entry.Context, "", 0),
		handler:     handler,
		incarnation: localIncarnation,
	}
	local := incarnatedSolicitationExchange(hash, localIncarnation, 2, 3)
	remote := incarnatedSolicitationExchange(hash, remoteIncarnation, 3, 2)

	// Register both links ready with the controller.
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		c.solicitations[ss] = struct{}{}
		for _, ls := range []*linkState{lan, relayed} {
			ls := ls
			c.links[ls.ml.GetLinkUUID()] = ls
			ls.localExchange = local
			ls.remoteExchange = remote
			ls.controlStreams = 1
		}
		broadcast()
	})

	// The pair opens on the higher-ranked link.
	c.evaluateMatches(t.Context(), lan, local, remote)
	recvTestValue(t, lan.ml.(*testMountedLink).openCh, "lan open")

	// The relayed link completes its exchange and resolves the pair without
	// opening a duplicate stream.
	c.evaluateMatches(t.Context(), relayed, local, remote)
	assertNoTestValue(t, relayed.ml.(*testMountedLink).openCh, "relayed open")

	// Both links settle: the pair resolved on each.
	for _, ls := range []*linkState{lan, relayed} {
		matchKey := encodeSolicitationMatch(ls, solicitationMatch{
			hash:              hash,
			localIncarnation:  localIncarnation,
			remoteIncarnation: remoteIncarnation,
			incarnated:        true,
		})
		c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			if !ls.matched[matchKey] {
				t.Fatalf("link left its pair unresolved")
			}
		})
	}
}

// TestEvaluateMatchesOpensLegacyPairOnEveryLink checks that a legacy
// hash-only pair opens on every link regardless of rank, because a legacy
// pair is suppressed for the lifetime of its link and could never re-open.
func TestEvaluateMatchesOpensLegacyPairOnEveryLink(t *testing.T) {
	// Register one solicitation shared by a LAN and a relayed link.
	c := newTestSolicitController(t)
	lan := newTestLinkState(peer.ID("a"), peer.ID("b"))
	relayed := newTestLinkState(peer.ID("a"), peer.ID("b"))
	lan.ml.(*testMountedLink).pathClass = link.PathLAN
	lan.ml.(*testMountedLink).uuid = 2
	lan.ml.(*testMountedLink).openCh = make(chan protocol.ID, 4)
	relayed.ml.(*testMountedLink).pathClass = link.PathRelay

	// Describe one legacy hash-only offer.
	handler := newTestResolverHandler()
	entry := link_solicit.SolicitEntry{
		ProtocolID: protocol.ID("test/legacy"),
		Context:    []byte("ctx"),
	}
	hash := link_solicit.ComputeProtocolHash(relayed.sessionID, entry.ProtocolID, entry.Context)
	ss := &solicitState{
		ctx:     t.Context(),
		dir:     link_solicit.NewSolicitProtocol(entry.ProtocolID, entry.Context, "", 0),
		handler: handler,
	}
	exchange := legacySolicitationExchange([][]byte{hash})
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		c.solicitations[ss] = struct{}{}
		for _, ls := range []*linkState{lan, relayed} {
			ls := ls
			c.links[ls.ml.GetLinkUUID()] = ls
		}
		broadcast()
	})

	// The legacy pair opens on both links whatever their rank.
	c.evaluateMatches(t.Context(), lan, exchange, exchange)
	recvTestValue(t, lan.ml.(*testMountedLink).openCh, "lan legacy open")
	c.evaluateMatches(t.Context(), relayed, exchange, exchange)
	recvTestValue(t, relayed.ml.(*testMountedLink).openCh, "relayed legacy open")
}
