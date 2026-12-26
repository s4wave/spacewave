package daemon

import (
	"testing"

	"github.com/aperturerobotics/cli"
	"github.com/s4wave/spacewave/net/peer"
)

func BenchmarkParseDialerAddrs(b *testing.B) {
	p1, err := peer.NewPeer(nil)
	if err != nil {
		b.Fatal(err)
	}
	p2, err := peer.NewPeer(nil)
	if err != nil {
		b.Fatal(err)
	}
	ss := *cli.NewStringSlice(
		p1.GetPeerID().String()+"@127.0.0.1:4001",
		p2.GetPeerID().String()+"@127.0.0.1:4002",
	)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m, err := parseDialerAddrs(ss)
		if err != nil || len(m) != 2 {
			b.Fatalf("parseDialerAddrs: len=%d err=%v", len(m), err)
		}
	}
}
