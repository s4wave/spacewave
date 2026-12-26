package volume

import (
	"testing"

	"github.com/s4wave/spacewave/net/peer"
)

func TestNewVolumeID(t *testing.T) {
	p, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	pid := p.GetPeerID()
	want := "hydra/volume/kvtxinmem/" + pid.String()
	if got := NewVolumeID("hydra/volume/kvtxinmem", pid); got != want {
		t.Fatalf("NewVolumeID = %q, want %q", got, want)
	}
}

func BenchmarkNewVolumeID(b *testing.B) {
	p, err := peer.NewPeer(nil)
	if err != nil {
		b.Fatal(err)
	}
	pid := p.GetPeerID()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		id := NewVolumeID("hydra/volume/kvtxinmem", pid)
		if len(id) == 0 {
			b.Fatal("empty")
		}
	}
}
