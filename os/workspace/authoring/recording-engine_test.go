package os_workspace_authoring_test

import (
	"context"
	"sync"

	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// recordingEngine wraps an os_kconfig.Engine to record every ScratchDir passed
// to Catalog and Evaluate so tests can verify private per-op temp isolation.
type recordingEngine struct {
	// inner evaluates Kconfig requests.
	inner os_kconfig.Engine
	// mtx guards dirs.
	mtx sync.Mutex
	// dirs records ScratchDir paths observed across calls.
	dirs []string
}

// Catalog records req.ScratchDir and delegates to inner.
func (r *recordingEngine) Catalog(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainCatalog, error) {
	r.record(req.ScratchDir)
	return r.inner.Catalog(ctx, req)
}

// Evaluate records req.ScratchDir and delegates to inner.
func (r *recordingEngine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	r.record(req.ScratchDir)
	return r.inner.Evaluate(ctx, req)
}

// Dirs returns a copy of all recorded ScratchDir paths.
func (r *recordingEngine) Dirs() []string {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	out := make([]string, len(r.dirs))
	copy(out, r.dirs)
	return out
}

// record appends dir under r.mtx.
func (r *recordingEngine) record(dir string) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.dirs = append(r.dirs, dir)
}

// _ is a type assertion.
var _ os_kconfig.Engine = (*recordingEngine)(nil)
