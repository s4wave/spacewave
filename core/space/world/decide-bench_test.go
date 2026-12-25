package space_world

import (
	"slices"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/world"
)

// BenchmarkDecidePending accepts every pending admission of a write burst in
// one head install, which the adapter does under the lock its writers and
// readers share.
func BenchmarkDecidePending(b *testing.B) {
	for _, burst := range []int{64, 1024} {
		b.Run("burst="+strconv.Itoa(burst), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				// Queue the burst.
				b.StopTimer()
				a := &Adapter{}
				adms := make([]*spaceAdmission, burst)
				for i := range adms {
					adms[i] = &spaceAdmission{a: a, state: admissionPlaced, done: make(chan struct{})}
				}
				a.pending = slices.Clone(adms)

				// Decide it in admission order, as installHead does.
				b.StartTimer()
				a.decide(adms, world.Accepted, "", nil)
			}
		})
	}
}
