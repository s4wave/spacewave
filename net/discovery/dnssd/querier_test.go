package dnssd

import (
	"net"
	"testing"
	"time"
)

// TestIfaceCacheAndQueryBackoff verifies that interface listing is cached
// until ifaceRefreshEvery and that query intervals back off and reset cleanly.
func TestIfaceCacheAndQueryBackoff(t *testing.T) {
	calls := 0
	ifaces := []net.Interface{{Index: 1, Name: "en0", Flags: net.FlagUp | net.FlagMulticast}}
	cache := &ifaceCache{
		listFn: func() ([]net.Interface, error) {
			calls++
			return ifaces, nil
		},
	}

	base := time.Unix(100, 0)
	got, changed := cache.get(base)
	if calls != 1 || !changed || len(got) != 1 {
		t.Fatalf("first get: calls=%d changed=%v len=%d", calls, changed, len(got))
	}
	if _, changed = cache.get(base.Add(ifaceRefreshEvery - time.Second)); calls != 1 || changed {
		t.Fatalf("cached get: calls=%d changed=%v", calls, changed)
	}
	if _, changed = cache.get(base.Add(ifaceRefreshEvery)); calls != 2 || changed {
		t.Fatalf("unchanged refresh: calls=%d changed=%v", calls, changed)
	}
	ifaces = append(ifaces, net.Interface{Index: 2, Name: "en1", Flags: net.FlagUp | net.FlagMulticast})
	if got, changed = cache.get(base.Add(2 * ifaceRefreshEvery)); calls != 3 || !changed || len(got) != 2 {
		t.Fatalf("changed refresh: calls=%d changed=%v len=%d", calls, changed, len(got))
	}

	d := queryMinEvery
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 15 * time.Second}
	for i, w := range want {
		d = nextQueryDelay(d, false)
		if d != w {
			t.Fatalf("step %d: got %v want %v", i, d, w)
		}
	}
	if d = nextQueryDelay(d, true); d != queryMinEvery {
		t.Fatalf("reset: got %v want %v", d, queryMinEvery)
	}
}
