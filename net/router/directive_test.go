package router

import "testing"

// TestDiscoverRoutesEquivalence checks that only requests for one protocol
// between the same peers share a directive.
func TestDiscoverRoutesEquivalence(t *testing.T) {
	dir := NewDiscoverRoutesWithPeerIDs("proto", "local", "remote")
	for _, tc := range []struct {
		name  string
		other *DiscoverRoutesWithPeerIDs
		want  bool
	}{
		{"same", NewDiscoverRoutesWithPeerIDs("proto", "local", "remote"), true},
		{"other local peer", NewDiscoverRoutesWithPeerIDs("proto", "other", "remote"), false},
		{"other remote peer", NewDiscoverRoutesWithPeerIDs("proto", "local", "other"), false},
		{"other protocol", NewDiscoverRoutesWithPeerIDs("other", "local", "remote"), false},
	} {
		if got := dir.IsEquivalent(tc.other); got != tc.want {
			t.Errorf("%s: equivalent = %v, want %v", tc.name, got, tc.want)
		}
	}
}
