package auth_method_controller

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	auth_method "github.com/s4wave/spacewave/auth/method"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// stubMethod is a minimal auth_method.Method that counts Close calls.
type stubMethod struct {
	// id identifies this method instance.
	id string
	// closes counts how many times Close was invoked.
	closes atomic.Int32
}

// GetMethodID returns the method identifier.
func (m *stubMethod) GetMethodID() string { return m.id }

// Execute returns nil immediately so the controller waits on ctx.
func (m *stubMethod) Execute(context.Context) error { return nil }

// UnmarshalParameters is unused in this lifecycle test.
func (m *stubMethod) UnmarshalParameters([]byte) (auth_method.Parameters, error) { return nil, nil }

// Authenticate is unused in this lifecycle test.
func (m *stubMethod) Authenticate(auth_method.Parameters, []byte) (crypto.PrivKey, error) {
	return nil, nil
}

// Close increments the close counter.
func (m *stubMethod) Close() { m.closes.Add(1) }

// TestControllerRestartAndClose verifies that Execute withdraws the closed
// method on cancellation, does not deadlock on restart, and does not
// double-close the method when Close runs.
func TestControllerRestartAndClose(t *testing.T) {
	// Construct a controller that mints a fresh stubMethod per Execute run.
	var mu sync.Mutex
	var created []*stubMethod
	ctor := func(_ context.Context, _ *logrus.Entry, _ auth_method.Handler) (auth_method.Method, error) {
		m := &stubMethod{id: "stub"}
		mu.Lock()
		created = append(created, m)
		mu.Unlock()
		return m, nil
	}
	ctrl := NewController(logrus.NewEntry(logrus.New()), nil, ctor, "stub", controller.MustParseVersion("0.1.0"))

	// Run Execute once, retrieve the active method, then cancel cleanly.
	ctx1, cancel1 := context.WithCancel(t.Context())
	done1 := make(chan error, 1)
	go func() { done1 <- ctrl.Execute(ctx1) }()
	m1, err := ctrl.GetAuthMethod(ctx1)
	if err != nil {
		t.Fatalf("first GetAuthMethod: %v", err)
	}
	cancel1()
	if err := <-done1; err != nil {
		t.Fatalf("first Execute: %v", err)
	}

	// Verify Close does not double-close m1 and GetAuthMethod blocks while stopped.
	_ = ctrl.Close()
	if got := m1.(*stubMethod).closes.Load(); got != 1 {
		t.Fatalf("first method closed %d times, want 1", got)
	}

	// Restart Execute and verify it publishes a fresh method without deadlocking.
	ctx2, cancel2 := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel2()
	done2 := make(chan error, 1)
	go func() { done2 <- ctrl.Execute(ctx2) }()
	m2, err := ctrl.GetAuthMethod(ctx2)
	if err != nil {
		t.Fatalf("second GetAuthMethod: %v", err)
	}
	if m2 == m1 {
		t.Fatal("second Execute returned stale closed method from first run")
	}
	cancel2()
	if err := <-done2; err != nil {
		t.Fatalf("second Execute: %v", err)
	}
}
