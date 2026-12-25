package link_solicit_controller

import (
	"context"
	"encoding/binary"
	"io"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/net/link"
	link_solicit "github.com/s4wave/spacewave/net/link/solicit"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/sirupsen/logrus"
)

// buildSettledController returns a controller whose offers are all matched and
// delivered on every link, and the pairs of the first link.
func buildSettledController(tb testing.TB, offers, links int) (*Controller, *linkState, []solicitationMatch) {
	// Construct a controller that never logs.
	tb.Helper()
	log := logrus.New()
	log.SetOutput(io.Discard)
	c, err := NewController(logrus.NewEntry(log), &Config{})
	if err != nil {
		tb.Fatal(err)
	}

	// Register each offer under its own incarnation.
	for i := range offers {
		incarnation := make([]byte, solicitationIncarnationSize)
		binary.BigEndian.PutUint64(incarnation, uint64(i)+1)
		c.solicitations[&solicitState{
			dir: link_solicit.NewSolicitProtocol(
				protocol.ID("bench/protocol"), []byte("context-"+strconv.Itoa(i)), "", 0,
			),
			handler:     newTestResolverHandler(),
			ctx:         context.Background(),
			incarnation: incarnation,
		}] = struct{}{}
	}

	// Mirror the offers from each remote and deliver every matched pair.
	var first *linkState
	var pairs []solicitationMatch
	for i := range links {
		ls := newTestLinkState(peer.ID("local"), peer.ID("remote-"+strconv.Itoa(i)))
		ml := ls.ml.(*testMountedLink)
		ml.uuid, ml.pathClass = uint64(i)+1, link.PathUnknown
		ls.controlStreams = 1
		ls.localExchange = c.computeExchange(ls, c.getSolicitationOffers(ls.ml))
		ls.localExchange.generation, ls.localExchange.acknowledgedGeneration = 1, 1
		ls.remoteExchange = cloneSolicitationExchange(ls.localExchange)
		matches := findSolicitationMatches(ls.localExchange, ls.remoteExchange)
		for _, match := range matches {
			ls.matched[encodeSolicitationMatch(ls, match)] = true
		}
		c.links[ml.uuid] = ls
		if first == nil {
			first, pairs = ls, matches
		}
	}
	return c, first, pairs
}

// BenchmarkReportSettled measures the settlement report every solicitation
// state change runs, over four links.
func BenchmarkReportSettled(b *testing.B) {
	for _, offers := range []int{16, 64, 256} {
		b.Run("offers="+strconv.Itoa(offers), func(b *testing.B) {
			c, _, _ := buildSettledController(b, offers, 4)
			b.ReportAllocs()
			for b.Loop() {
				c.reportSettled()
			}
		})
	}
}

// BenchmarkMatchSolicitations measures finding the live local offer of one
// incarnated pair, which each solicited stream does several times.
func BenchmarkMatchSolicitations(b *testing.B) {
	for _, offers := range []int{16, 256} {
		b.Run("offers="+strconv.Itoa(offers), func(b *testing.B) {
			c, ls, pairs := buildSettledController(b, offers, 1)
			b.ReportAllocs()
			for b.Loop() {
				if len(c.matchSolicitations(ls, pairs[0])) != 1 {
					b.Fatal("pair did not match its offer")
				}
			}
		})
	}
}
