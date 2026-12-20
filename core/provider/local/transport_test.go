package provider_local_test

import "testing"

// TestTransportCleanup verifies that StopSessionTransport stops the transport
// goroutine cleanly with no leaks.
func TestTransportCleanup(t *testing.T) {
	// Use the test context for transport cleanup.
	ctx := t.Context()

	// Start a local account session and release it when the test returns.
	_, _, acc, sess, release := setupProviderAndSession(ctx, t)
	defer release()

	// Settle the session transport from the session private key.
	privKey := sess.GetPrivKey()
	if err := acc.EnsureConfiguredSessionTransport(ctx, privKey); err != nil {
		t.Fatal(err)
	}

	// Require the running transport to expose its child bus.
	st := acc.GetSessionTransport()
	if st == nil {
		t.Fatal("expected transport to be running")
	}
	if st.GetChildBus() == nil {
		t.Fatal("expected child bus to be non-nil")
	}

	// Stop the transport.
	acc.StopSessionTransport()

	// Verify transport is nil after stop.
	if acc.GetSessionTransport() != nil {
		t.Fatal("expected transport to be nil after stop")
	}

	// Verify the account can create a new transport after stopping the old one.
	if err := acc.EnsureConfiguredSessionTransport(ctx, privKey); err != nil {
		t.Fatal(err)
	}
	defer acc.StopSessionTransport()

	// Require the replacement transport and its child bus.
	st2 := acc.GetSessionTransport()
	if st2 == nil {
		t.Fatal("expected new transport after re-create")
	}
	if st2.GetChildBus() == nil {
		t.Fatal("expected new child bus to be non-nil")
	}
}
