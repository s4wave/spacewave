package os_sources

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

// orderDependenciesByScan is the direct statement of the OrderDependencies
// rule: it scans every remaining name for each one it emits.
func orderDependenciesByScan(names []string, required, optional map[string][]string) ([]string, bool) {
	emitted := make(map[string]bool)
	waiting := func(deps []string) int {
		count := 0
		for _, dep := range deps {
			if !emitted[dep] {
				count++
			}
		}
		return count
	}
	var ordered []string
	for len(ordered) < len(names) {
		best, bestCount := "", 0
		for _, name := range names {
			if emitted[name] || waiting(required[name]) != 0 {
				continue
			}
			count := waiting(optional[name])
			if best == "" || count < bestCount || (count == bestCount && name < best) {
				best, bestCount = name, count
			}
		}
		if best == "" {
			return ordered, false
		}
		emitted[best] = true
		ordered = append(ordered, best)
	}
	return ordered, true
}

// TestOrderDependenciesMatchesScan compares the queue with a full scan over
// random graphs, including optional and required cycles.
func TestOrderDependenciesMatchesScan(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	cyclic := 0
	for range 400 {
		// Build a graph whose required edges mostly point at earlier names.
		count := 1 + rng.IntN(20)
		names := make([]string, count)
		for i := range names {
			names[i] = fmt.Sprintf("pkg-%02d", i)
		}
		required := make(map[string][]string)
		optional := make(map[string][]string)
		for i, name := range names {
			if i != 0 && rng.IntN(3) == 0 {
				required[name] = append(required[name], names[rng.IntN(i)])
			}
			if rng.IntN(60) == 0 {
				required[name] = append(required[name], names[rng.IntN(count)])
			}
			for range rng.IntN(4) {
				optional[name] = append(optional[name], names[rng.IntN(count)])
			}
		}

		// Require the same order and the same cycle verdict.
		got, gotOK := OrderDependencies(names, required, optional)
		want, wantOK := orderDependenciesByScan(names, required, optional)
		if gotOK != wantOK || !slices.Equal(got, want) {
			t.Fatalf("OrderDependencies() = %v, %v\nwant %v, %v\nrequired %v\noptional %v", got, gotOK, want, wantOK, required, optional)
		}
		if !gotOK {
			cyclic++
		}
	}
	if cyclic == 0 {
		t.Fatal("no generated graph had a required cycle")
	}
}

// TestParseKernelConfigKeepsLinesAfterALongOne requires an assignment longer
// than a scanner's default buffer to hide nothing after it.
func TestParseKernelConfigKeepsLinesAfterALongOne(t *testing.T) {
	long := slices.Repeat([]byte("x"), 70*1024)
	raw := slices.Concat([]byte("CONFIG_EXTRA_FIRMWARE=\""), long, []byte("\"\r\nCONFIG_AFTER=y"))
	cfg := ParseKernelConfig(raw)
	if cfg["CONFIG_AFTER"] != "y" || len(cfg["CONFIG_EXTRA_FIRMWARE"]) != len(long)+2 {
		t.Fatalf("CONFIG_AFTER = %q, firmware value has %d bytes", cfg["CONFIG_AFTER"], len(cfg["CONFIG_EXTRA_FIRMWARE"]))
	}
}
