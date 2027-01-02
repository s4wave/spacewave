package main

import "testing"

// TestTargetMultiaddr checks that streams are forwarded to the configured
// target.
func TestTargetMultiaddr(t *testing.T) {
	// Convert valid targets.
	for target, want := range map[string]string{
		targetAddr:             "/ip4/127.0.0.1/tcp/5593",
		"http://127.0.0.1":     "/ip4/127.0.0.1/tcp/80",
		"https://[::1]/path":   "/ip6/::1/tcp/443",
		"http://10.1.2.3:8080": "/ip4/10.1.2.3/tcp/8080",
	} {
		got, err := targetMultiaddr(target)
		if err != nil || got != want {
			t.Errorf("targetMultiaddr(%q) = %q, %v, want %q", target, got, err, want)
		}
	}

	// Refuse targets that name no http service.
	for _, target := range []string{"", "127.0.0.1:80", "ftp://127.0.0.1", "http://:80"} {
		if got, err := targetMultiaddr(target); err == nil {
			t.Errorf("targetMultiaddr(%q) = %q, want an error", target, got)
		}
	}
}
