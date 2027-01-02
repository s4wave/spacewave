package resource_proxy

import (
	"strconv"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
)

func encodeChildResponse(id uint32) []byte {
	out := protowire.AppendTag(nil, childIDField, protowire.VarintType)
	return protowire.AppendVarint(out, uint64(id))
}

func TestGenerationChildOpenLookupDropOrder(t *testing.T) {
	p := NewProxy(t.Context(), Rules{}, nil)
	g := &generation{p: p}
	b := &binding{children: make(map[uint32]*child)}
	g.bound = b

	var proxyIDs []uint32
	for i := uint32(1); i <= 10; i++ {
		msg, ok := g.opened(b, nil, replay{}, encodeChildResponse(i))
		if !ok {
			t.Fatal("opened returned false")
		}
		pid, ok := readChildID(msg)
		if !ok {
			t.Fatal("readChildID failed")
		}
		proxyIDs = append(proxyIDs, pid)
	}

	// Drop an interior child and verify open order of the rest.
	g.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		ch := g.childLocked(proxyIDs[4])
		if ch == nil {
			t.Fatal("childLocked returned nil")
		}
		g.dropLocked(ch)
		if g.childLocked(proxyIDs[4]) != nil {
			t.Fatal("dropped child still found")
		}
	})

	got := g.childIDs()
	if len(got) != 9 {
		t.Fatalf("got %d children, want 9", len(got))
	}
	for i, id := range got {
		want := proxyIDs[i]
		if i >= 4 {
			want = proxyIDs[i+1]
		}
		if id != want {
			t.Fatalf("childIDs[%d] = %d, want %d", i, id, want)
		}
	}
}

func BenchmarkChildAdoptReleaseScaling(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			for b.Loop() {
				b.StopTimer()
				p := NewProxy(b.Context(), Rules{}, nil)
				g := &generation{p: p}
				bnd := &binding{children: make(map[uint32]*child, n)}
				g.bound = bnd
				ids := make([]uint32, n)
				for i := range n {
					msg, ok := g.opened(bnd, nil, replay{}, encodeChildResponse(uint32(i+1)))
					if !ok {
						b.Fatal("opened failed")
					}
					pid, _ := readChildID(msg)
					ids[i] = pid
				}
				b.StartTimer()
				g.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
					for _, id := range ids {
						ch := g.childLocked(id)
						if ch != nil {
							g.dropLocked(ch)
						}
					}
				})
			}
		})
	}
}
