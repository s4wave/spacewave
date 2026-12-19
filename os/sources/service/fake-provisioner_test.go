package os_sources_service_test

import (
	"context"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
)

// fakeSubSpaceProvisioner creates isolated in-memory Forge testbed Worlds as
// disposable child Spaces for hermetic unit tests.
type fakeSubSpaceProvisioner struct {
	// mtx guards spaces, cancels, and lifecycle counters.
	mtx sync.Mutex
	// spaces stores created child Worlds keyed by childSpaceID for reconnect tests.
	spaces map[string]*forge_testbed.Testbed
	// cancels releases persisted child World backing contexts on Close.
	cancels []context.CancelFunc
	// createCount tracks provisioned disposable child Spaces.
	createCount int
	// releaseCount tracks disposed live child Space/worker handles.
	releaseCount int
	// openCount tracks read-only OpenSourceSpace mounts.
	openCount int
	// openReleaseCount tracks released read-only OpenSourceSpace mounts.
	openReleaseCount int
	// onCreate optionally configures each newly provisioned child testbed (e.g. starting real bwrap Worker).
	onCreate func(ctx context.Context, tb *forge_testbed.Testbed, req os_sources_service.CreateSourceSpaceRequest) (string, func(), error)
}

// CreateSourceSpace provisions a fresh isolated in-memory child Space World.
func (p *fakeSubSpaceProvisioner) CreateSourceSpace(
	ctx context.Context,
	req os_sources_service.CreateSourceSpaceRequest,
) (*os_sources_service.IsolatedSourceSpace, error) {
	// Boot an independent Forge testbed World whose persisted storage outlives live worker disposal.
	storeCtx, storeCancel := context.WithCancel(context.Background())
	tb, err := forge_testbed.Default(storeCtx)
	if err != nil {
		storeCancel()
		return nil, err
	}
	lifeCtx := req.LifecycleCtx
	if lifeCtx == nil {
		lifeCtx = context.WithoutCancel(ctx)
	}
	runCtx, runCancel := context.WithCancel(lifeCtx)

	// Run optional child worker bootstrap bound to runCtx so Release disposes it immediately.
	childID := "child-space-" + req.HandoffID
	var workerPeerID string
	var extraRelease func()
	if p.onCreate != nil {
		workerPeerID, extraRelease, err = p.onCreate(runCtx, tb, req)
		if err != nil {
			runCancel()
			tb.Release()
			storeCancel()
			return nil, err
		}
	}

	// Retain the persisted child Space handle for read-only reconnect while tracking live disposal.
	p.mtx.Lock()
	if p.spaces == nil {
		p.spaces = make(map[string]*forge_testbed.Testbed)
	}
	p.spaces[childID] = tb
	p.cancels = append(p.cancels, storeCancel)
	p.createCount++
	p.mtx.Unlock()
	var releaseOnce sync.Once
	return &os_sources_service.IsolatedSourceSpace{
		ChildSpaceID: childID,
		EngineID:     tb.EngineID,
		Engine:       tb.Engine,
		WorldState:   tb.WorldState,
		ClusterKey:   req.ClusterKey,
		WorkerPeerID: workerPeerID,
		Sender:       req.Sender,
		Release: func() {
			// Dispose live worker and run context immediately while keeping persisted World readable.
			releaseOnce.Do(func() {
				if extraRelease != nil {
					extraRelease()
				}
				runCancel()
				p.mtx.Lock()
				p.releaseCount++
				p.mtx.Unlock()
			})
		},
	}, nil
}

// OpenSourceSpace returns the WorldState of a previously created child Space.
func (p *fakeSubSpaceProvisioner) OpenSourceSpace(
	_ context.Context,
	childSpaceID string,
) (world.WorldState, func(), error) {
	// Locate the persisted child World and count read-only mount acquisition and release.
	p.mtx.Lock()
	tb, ok := p.spaces[childSpaceID]
	if ok && tb != nil {
		p.openCount++
	}
	p.mtx.Unlock()
	if !ok || tb == nil {
		return nil, nil, errors.Wrapf(os_sources_service.ErrHandoffNotFound, "child space %q", childSpaceID)
	}
	var closeOnce sync.Once
	return tb.WorldState, func() {
		// Record read-only mount release once.
		closeOnce.Do(func() {
			p.mtx.Lock()
			p.openReleaseCount++
			p.mtx.Unlock()
		})
	}, nil
}

// Close releases all persisted in-memory child Space testbeds created during a test.
func (p *fakeSubSpaceProvisioner) Close() {
	// Snapshot testbeds and backing cancels under lock before releasing them.
	p.mtx.Lock()
	tbs := make([]*forge_testbed.Testbed, 0, len(p.spaces))
	for _, tb := range p.spaces {
		tbs = append(tbs, tb)
	}
	cancels := p.cancels
	p.spaces = nil
	p.cancels = nil
	p.mtx.Unlock()
	for _, tb := range tbs {
		tb.Release()
	}
	for _, cancel := range cancels {
		cancel()
	}
}

// counts returns (createCount, releaseCount, openCount, openReleaseCount).
func (p *fakeSubSpaceProvisioner) counts() (int, int, int, int) {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	return p.createCount, p.releaseCount, p.openCount, p.openReleaseCount
}

// _ is a type assertion.
var _ os_sources_service.SubSpaceProvisioner = (*fakeSubSpaceProvisioner)(nil)
