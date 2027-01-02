package loadedplugins

import (
	"strconv"
	"testing"
)

// TestSetPluginStateTracksDesiredIndex verifies desired-set indexing stays in
// sync across Reconcile, SetPluginState, and Reset.
func TestSetPluginStateTracksDesiredIndex(t *testing.T) {
	var st State
	st.Reconcile([]string{"p1", "p2"})
	st.SetPluginState("p2", true, true)
	st.SetPluginState("unknown", true, true)

	got, _ := st.GetAndWaitCh()
	if len(got) != 1 || got[0] != "p2" {
		t.Fatalf("expected [p2], got %v", got)
	}

	st.Reset()
	st.SetPluginState("p2", true, true)
	got, _ = st.GetAndWaitCh()
	if len(got) != 0 {
		t.Fatalf("expected empty after Reset, got %v", got)
	}
}

// BenchmarkSetPluginState measures n vs 10n scaling when recording terminal
// states for all n desired plugins.
func BenchmarkSetPluginState(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			ids := make([]string, n)
			for i := range n {
				ids[i] = "plugin-" + strconv.Itoa(i)
			}
			var st State
			st.Reconcile(ids)
			b.ResetTimer()
			for b.Loop() {
				for _, id := range ids {
					st.SetPluginState(id, true, true)
				}
				for _, id := range ids {
					st.SetPluginState(id, false, false)
				}
			}
		})
	}
}
