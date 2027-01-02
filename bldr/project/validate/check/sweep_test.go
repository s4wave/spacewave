//go:build !js

package bldr_project_validate_check

import (
	"slices"
	"strconv"
	"testing"

	validate "github.com/s4wave/spacewave/bldr/project/validate"
)

// TestCheckLockRefusalsDeterministic verifies missing-dependency refusals are
// emitted in deterministic name order across repeated runs.
func TestCheckLockRefusalsDeterministic(t *testing.T) {
	direct := make(map[string]bool, 32)
	for i := range 32 {
		direct["pkg-"+strconv.Itoa(i)] = true
	}

	var first []string
	for run := range 20 {
		c := &checker{v: &validate.Validation{}}
		c.checkLock([]byte(`{"lockfileVersion":1,"packages":{}}`), direct)
		if len(c.v.Refusals) != len(direct) {
			t.Fatalf("expected %d unpinned refusals, got %d: %v", len(direct), len(c.v.Refusals), c.v.Refusals)
		}
		reasons := make([]string, len(c.v.Refusals))
		for i, r := range c.v.Refusals {
			reasons[i] = r.GetReason()
		}
		if run == 0 {
			first = reasons
			if !slices.IsSorted(first) {
				t.Fatalf("expected sorted refusal order, got %v", first[:5])
			}
			continue
		}
		if !slices.Equal(first, reasons) {
			t.Fatalf("run %d refusal order differed from run 0", run)
		}
	}
}

// BenchmarkCheckerRefuse measures n vs 10n scaling for distinct refusal
// deduplication inside checker.refuse.
func BenchmarkCheckerRefuse(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			reasons := make([]string, n)
			for i := range n {
				reasons[i] = "bun.lock does not pin the direct dependency pkg-" + strconv.Itoa(i) + "."
			}
			b.ResetTimer()
			for b.Loop() {
				c := &checker{v: &validate.Validation{}}
				for _, r := range reasons {
					c.refuse(validate.RefusalKind_REFUSAL_KIND_UNPINNED_DEPENDENCY, r)
				}
				if len(c.v.Refusals) != n {
					b.Fatalf("expected %d refusals, got %d", n, len(c.v.Refusals))
				}
			}
		})
	}
}
