//go:build !tinygo

package link_test

import (
	"context"
	"io"
	"runtime"
	"strconv"
	"testing"

	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/stream"
	stream_echo "github.com/s4wave/spacewave/net/stream/echo"
	"github.com/sirupsen/logrus"
)

// BenchmarkOpenStreamWithPeerEx measures opening and releasing a stream while
// other streams hold the link. The retained-B/op metric is the heap that each
// released stream leaves behind until the peer's demand ends.
func BenchmarkOpenStreamWithPeerEx(b *testing.B) {
	for _, others := range []int{1, 100, 1000} {
		b.Run("others="+strconv.Itoa(others), func(b *testing.B) {
			// Serve one live link to the peer.
			log := logrus.New()
			log.SetOutput(io.Discard)
			cb, _, err := cbc.NewCoreBus(b.Context(), logrus.NewEntry(log))
			if err != nil {
				b.Fatal(err)
			}
			rel, err := cb.AddHandler(directive.NewFuncHandler(
				func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
					if _, ok := di.GetDirective().(link.EstablishLinkWithPeer); !ok {
						return nil, nil
					}
					vals := []link.MountedLink{&stubLink{uuid: 1, path: link.PathLAN}}
					return directive.R(directive.NewValueResolver(vals), nil)
				},
			))
			if err != nil {
				b.Fatal(err)
			}
			defer rel()

			// Hold the other streams for the whole measurement.
			open := func() func() {
				_, release, err := link.OpenStreamWithPeerEx(
					b.Context(), cb, stream_echo.DefaultProtocolID, "local", "remote", 0, stream.OpenOpts{},
				)
				if err != nil {
					b.Fatal(err)
				}
				return release
			}
			for range others {
				defer open()()
			}

			// Open and release one stream at a time.
			before := heapInUse()
			b.ReportAllocs()
			for b.Loop() {
				open()()
			}
			b.ReportMetric(float64(heapInUse()-before)/float64(b.N), "retained-B/op")
		})
	}
}

// heapInUse returns the live heap after a collection.
func heapInUse() int64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return int64(stats.HeapAlloc) //nolint:gosec // the live heap fits in int64
}
