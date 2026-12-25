package psecho

import (
	"strconv"
	"sync"
	"testing"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/db/block"
)

// discardHandler is a resolver handler that drops each value.
type discardHandler struct {
	directive.ResolverHandler
}

// AddValue drops the value.
func (discardHandler) AddValue(directive.Value) (uint32, bool) { return 1, true }

// BenchmarkResolveWants measures many concurrent lookups whose blocks arrive
// one at a time.
func BenchmarkResolveWants(b *testing.B) {
	for _, n := range []int{16, 1024} {
		b.Run("wants="+strconv.Itoa(n), func(b *testing.B) {
			// Build the wanted blocks.
			blocks := make([][]byte, n)
			refs := make([]*block.BlockRef, n)
			for i := range refs {
				blocks[i] = []byte("block " + strconv.Itoa(i))
				ref, err := block.BuildBlockRef(blocks[i], nil)
				if err != nil {
					b.Fatal(err)
				}
				refs[i] = ref
			}

			// Resolve every want as its block arrives.
			b.ReportAllocs()
			for b.Loop() {
				c := newTestController(b)
				var wg sync.WaitGroup
				for _, ref := range refs {
					wg.Go(func() {
						_ = (&lookupResolver{c: c, ref: ref}).Resolve(b.Context(), discardHandler{})
					})
				}
				waitWants(c, n)
				for i, ref := range refs {
					if !c.deliver(ref, blocks[i]) {
						b.Fatal("block was not wanted")
					}
				}
				wg.Wait()
			}
		})
	}
}

// waitWants waits until the lookups added n wants.
func waitWants(c *Controller, n int) {
	for {
		var ch <-chan struct{}
		var added int
		c.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			ch, added = getWaitCh(), len(c.wants)
		})
		if added == n {
			return
		}
		<-ch
	}
}

// _ is a type assertion.
var _ directive.ResolverHandler = discardHandler{}
