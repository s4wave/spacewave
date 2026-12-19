package os_workspace_authoring_test

import (
	"context"
	"sync"

	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// gatingFixtureEngine delays one draft revision in Evaluate to test stale-response fencing.
type gatingFixtureEngine struct {
	// inner performs deterministic fixture evaluation.
	inner os_kconfig.Engine
	// delayRev selects which draft revision pauses on releaseRev1.
	delayRev uint64
	// once closes startedRev1 once.
	once sync.Once
	// startedRev1 signals that delayRev entered Evaluate.
	startedRev1 chan struct{}
	// releaseRev1 unblocks delayRev.
	releaseRev1 chan struct{}
}

// Catalog delegates to the inner fixture engine.
func (g *gatingFixtureEngine) Catalog(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainCatalog, error) {
	return g.inner.Catalog(ctx, req)
}

// Evaluate pauses the configured delayRev until releaseRev1 closes.
func (g *gatingFixtureEngine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	if req.DraftRevision == g.delayRev {
		g.once.Do(func() { close(g.startedRev1) })
		<-g.releaseRev1
	}
	return g.inner.Evaluate(ctx, req)
}

// _ is a type assertion.
var _ os_kconfig.Engine = (*gatingFixtureEngine)(nil)
