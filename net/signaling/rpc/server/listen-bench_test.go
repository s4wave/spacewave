package signaling_rpc_server

import (
	"context"
	"io"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/net/peer"
	signaling "github.com/s4wave/spacewave/net/signaling/rpc"
	"github.com/sirupsen/logrus"
)

// countListenStream ends its context after the listener announces want peers.
type countListenStream struct {
	testListenStream
	// want is the number of announcements left.
	want int
	// cancel ends the stream's context.
	cancel context.CancelFunc
}

// Send counts the announcement.
func (s *countListenStream) Send(*signaling.ListenResponse) error {
	if s.want--; s.want == 0 {
		s.cancel()
	}
	return nil
}

// BenchmarkListenBacklog measures announcing the session requests that wait
// for a peer when it attaches its listener.
func BenchmarkListenBacklog(b *testing.B) {
	for _, wants := range []int{16, 1024} {
		b.Run("wants="+strconv.Itoa(wants), func(b *testing.B) {
			// Queue session requests from distinct peers.
			log := logrus.New()
			log.SetOutput(io.Discard)
			pid := peer.ID("listener")
			server := NewServerWithIdentify(logrus.NewEntry(log), func(context.Context) (peer.ID, error) {
				return pid, nil
			})
			tkr, _ := server.getPeer(pid.String())
			for i := range wants {
				tkr.addWant("peer-" + strconv.Itoa(i))
			}

			// Attach a listener and announce every request.
			b.ReportAllocs()
			for b.Loop() {
				ctx, cancel := context.WithCancel(b.Context())
				strm := &countListenStream{testListenStream: testListenStream{ctx: ctx}, want: wants, cancel: cancel}
				if err := server.Listen(&signaling.ListenRequest{}, strm); err != context.Canceled {
					b.Fatal(err)
				}
			}
		})
	}
}

// _ is a type assertion.
var _ signaling.SRPCSignaling_ListenStream = (*countListenStream)(nil)
