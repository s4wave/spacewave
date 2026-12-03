//go:build !goscript

package timeseries

import (
	"bytes"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// TestFittedRandomWalk checks that a fitted series reads back within its
// tolerance at every sample time, that a gap reads as a stale marker, and
// that compaction re-appends the knots without moving them. It logs the bytes
// per sample beside XOR's.
func TestFittedRandomWalk(t *testing.T) {
	// A position in meters sampled at 100 Hz for a minute: a random walk with
	// measurement noise, and a gap of half a second in the middle.
	const (
		tolerance = 0.001
		step      = 10
		count     = 6000
		gapFrom   = 3000
		gapTo     = 3050
	)
	rng := rand.New(rand.NewPCG(1, 2))
	type sample struct {
		t int64
		v float64
	}
	var samples []sample
	walk := 0.0
	for i := range count {
		walk += rng.NormFloat64() * 0.0005
		if i >= gapFrom && i < gapTo {
			continue
		}
		samples = append(samples, sample{int64(i) * step, walk + rng.NormFloat64()*0.0003})
	}

	// Append the samples to a fitted window and an XOR window, with a stale
	// marker at the gap's start.
	fit, xor := NewWindow(0), NewWindow(0)
	enc := FittedEncoding(tolerance)
	stale := math.Float64frombits(value.StaleNaN)
	for _, s := range samples {
		if s.t == gapTo*step {
			if err := fit.Append(0, enc, gapFrom*step, stale); err != nil {
				t.Fatal(err)
			}
		}
		if err := fit.Append(0, enc, s.t, s.v); err != nil {
			t.Fatal(err)
		}
		if err := xor.Append(0, Encoding{}, s.t, s.v); err != nil {
			t.Fatal(err)
		}
	}
	seg := fit.Segment()
	chunks := seg.GetSeries()[0].GetChunks()
	if len(chunks) != 1 || chunks[0].GetEncoding() != ChunkEncoding_CHUNK_ENCODING_FITTED {
		t.Fatalf("want one fitted chunk, got %v", chunks)
	}

	// Read the knots and check every sample against the polyline between the
	// knots around it, and the gap against its stale marker.
	knots := readKnots(t, chunks[0])
	k := 0
	for _, s := range samples {
		for k+1 < len(knots) && knots[k+1].t <= s.t {
			k++
		}
		a := knots[k]
		got := a.v
		if a.t != s.t {
			b := knots[k+1]
			if math.IsNaN(a.v) || math.IsNaN(b.v) {
				t.Fatalf("sample at %d falls in a gap between knots %d and %d", s.t, a.t, b.t)
			}
			got = a.v + (b.v-a.v)*float64(s.t-a.t)/float64(b.t-a.t)
		}
		if d := math.Abs(got - s.v); d > tolerance*(1+1e-9) {
			t.Fatalf("sample at %d: read %v, appended %v, off by %v", s.t, got, s.v, d)
		}
	}
	gaps := 0
	for _, kn := range knots {
		if value.IsStaleNaN(kn.v) {
			gaps++
			if kn.t != gapFrom*step {
				t.Fatalf("gap knot at %d, want %d", kn.t, gapFrom*step)
			}
		}
	}
	if gaps != 1 {
		t.Fatalf("want one gap knot, got %d", gaps)
	}

	// Compact the segment: the polyline keeps every knot's value, dropping
	// only knots on the line between their neighbors, and compacting again
	// changes nothing.
	once := NewWindow(0)
	if err := appendSegment(once, seg); err != nil {
		t.Fatal(err)
	}
	onceSeg := once.Segment()
	merged := readKnots(t, onceSeg.GetSeries()[0].GetChunks()[0])
	m := 0
	for _, kn := range knots {
		for m+1 < len(merged) && merged[m+1].t <= kn.t {
			m++
		}
		a, got := merged[m], merged[m].v
		if a.t != kn.t {
			b := merged[m+1]
			got = a.v + (b.v-a.v)*float64(kn.t-a.t)/float64(b.t-a.t)
		}
		same := got == kn.v || math.Abs(got-kn.v) < tolerance*1e-9 || (math.IsNaN(got) && math.IsNaN(kn.v))
		if !same {
			t.Fatalf("compaction moved the knot at %d from %v to %v", kn.t, kn.v, got)
		}
	}
	twice := NewWindow(0)
	if err := appendSegment(twice, onceSeg); err != nil {
		t.Fatal(err)
	}
	again := twice.Segment().GetSeries()[0].GetChunks()[0].GetData()
	if !bytes.Equal(again, onceSeg.GetSeries()[0].GetChunks()[0].GetData()) {
		t.Fatal("a second compaction changed the knots")
	}

	// Log the bytes per sample of both encodings.
	xorBytes := 0
	for _, c := range xor.Segment().GetSeries()[0].GetChunks() {
		xorBytes += len(c.GetData())
	}
	fitBytes := len(chunks[0].GetData())
	n := float64(len(samples))
	t.Logf("%d samples: fitted %d knots, %d bytes, %.3f B/sample; xor %d bytes, %.3f B/sample; %.1fx smaller",
		len(samples), len(knots), fitBytes, float64(fitBytes)/n, xorBytes, float64(xorBytes)/n, float64(xorBytes)/float64(fitBytes))
}

// knot is a decoded fitted knot.
type knot struct {
	t int64
	v float64
}

// readKnots decodes a fitted chunk's knots.
func readKnots(t *testing.T, c *Chunk) []knot {
	t.Helper()
	smp, _, err := c.Decode()
	if err != nil {
		t.Fatal(err)
	}
	var out []knot
	it := smp.Iterator(nil)
	for it.Next() == chunkenc.ValFloat {
		kt, kv := it.At()
		out = append(out, knot{kt, kv})
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	if out[0].t != c.GetMinTime() || out[len(out)-1].t != c.GetMaxTime() {
		t.Fatalf("knots span %d to %d, chunk %d to %d", out[0].t, out[len(out)-1].t, c.GetMinTime(), c.GetMaxTime())
	}
	return out
}
