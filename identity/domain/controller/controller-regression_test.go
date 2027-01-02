package identity_domain_controller

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/identity"
	identity_domain "github.com/s4wave/spacewave/identity/domain"
	"github.com/sirupsen/logrus"
)

// stubDomain is a minimal identity_domain.Domain for controller lifecycle tests.
type stubDomain struct {
	// info is the domain info returned by GetDomainInfo.
	info *identity_domain.DomainInfo
}

// GetDomainInfo returns the configured domain info.
func (d *stubDomain) GetDomainInfo() *identity_domain.DomainInfo { return d.info }

// Execute returns nil immediately so the controller waits on ctx.
func (d *stubDomain) Execute(context.Context) error { return nil }

// IdentityLookupEntity returns a not-found value.
func (d *stubDomain) IdentityLookupEntity(context.Context, identity.IdentityLookupEntity) (identity.IdentityLookupEntityValue, error) {
	return identity.NewIdentityLookupEntityValue(nil, true, nil), nil
}

// Close is a no-op for the stub domain.
func (d *stubDomain) Close() {}

// TestDomainControllerConcurrentGetAndRestart verifies that concurrent
// GetDomain callers racing Execute restarts never deadlock or race.
func TestDomainControllerConcurrentGetAndRestart(t *testing.T) {
	// Construct a domain controller backed by stubDomain.
	info := &identity_domain.DomainInfo{DomainId: "example.com", Name: "Example"}
	ctrl := NewController(
		logrus.NewEntry(logrus.New()),
		nil,
		"identity/domain/test",
		controller.MustParseVersion("0.1.0"),
		info,
		false,
		func(context.Context, *logrus.Entry, identity_domain.Handler) (identity_domain.Domain, error) {
			return &stubDomain{info: info}, nil
		},
	)

	// Hammer GetDomain while cycling Execute across multiple restarts.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stopGetters := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopGetters:
					return
				default:
				}
				getCtx, getCancel := context.WithTimeout(ctx, 5*time.Millisecond)
				_, _ = ctrl.GetDomain(getCtx)
				getCancel()
			}
		}()
	}

	// Cycle Execute 25 times; the channel-based base implementation can wedge on restart.
	for range 25 {
		runCtx, runCancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- ctrl.Execute(runCtx) }()
		if _, err := ctrl.GetDomain(ctx); err != nil {
			runCancel()
			t.Fatalf("GetDomain: %v", err)
		}
		runCancel()
		if err := <-done; err != nil {
			t.Fatalf("Execute: %v", err)
		}
	}
	close(stopGetters)
	wg.Wait()
}
