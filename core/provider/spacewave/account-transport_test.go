package provider_spacewave

import (
	"testing"
)

// TestSessionTransportsAreSeparate proves each Session of an account runs its
// own transport, which a restart replaces and its Session alone reports.
func TestSessionTransportsAreSeparate(t *testing.T) {
	// Start a transport for one of two Sessions.
	acc := NewTestProviderAccount(t, "http://example.invalid")
	one := &Session{tkr: &sessionTracker{a: acc, id: "one"}}
	two := &Session{tkr: &sessionTracker{a: acc, id: "two"}}
	priv, _ := generateTestKeypair(t)
	first, err := acc.startSessionTransport(t.Context(), "one", priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if running, _ := one.GetTransportSnapshotWithWait(); !running || one.GetSessionTransport() != first {
		t.Fatal("the Session does not report its running transport")
	}
	if running, _ := two.GetTransportSnapshotWithWait(); running || two.GetSessionTransport() != nil {
		t.Fatal("a Session reports another Session's transport")
	}
	if acc.getSessionBusForSession("one") != first.GetChildBus() || acc.getSessionBusForSession("two") != acc.p.b {
		t.Fatal("a Session does not use its own transport's bus")
	}

	// Restart it on the same key, as a renewed credential does.
	second, err := acc.startSessionTransport(t.Context(), "one", priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if second == first || first.GetChildBus() != nil {
		t.Fatal("the restart kept the old transport")
	}

	// Stop it.
	if err := acc.sessionTransport("one").Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if acc.getSessionBusForSession("one") != acc.p.b {
		t.Fatal("a stopped transport still carries its Session")
	}
}
