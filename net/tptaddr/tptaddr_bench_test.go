package tptaddr_test

import (
	"testing"

	"github.com/s4wave/spacewave/net/tptaddr"
)

var (
	tptIDSink   string
	tptAddrSink string
)

func BenchmarkParseTptAddr(b *testing.B) {
	const raw = "ws|wss://relay.spacewave.dev:443/ws"
	b.ReportAllocs()
	for b.Loop() {
		id, addr, err := tptaddr.ParseTptAddr(raw)
		if err != nil {
			b.Fatal(err)
		}
		tptIDSink = id
		tptAddrSink = addr
	}
}
