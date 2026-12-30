//go:build !js

package bldr_project_controller

import (
	"context"
	"sync"
	"time"

	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/promise"
)

// ManifestBuilderRef is a reference to a manifest builder.
type ManifestBuilderRef struct {
	// ref is the keyed reference retaining the manifest builder tracker.
	ref *keyed.KeyedRef[string, *manifestBuilderTracker]
	// tracker is the retained manifest builder tracker.
	tracker *manifestBuilderTracker
}

// newManifestBuilderRef constructs a ManifestBuilderRef.
func newManifestBuilderRef(ref *keyed.KeyedRef[string, *manifestBuilderTracker], tracker *manifestBuilderTracker) *ManifestBuilderRef {
	return &ManifestBuilderRef{ref: ref, tracker: tracker}
}

// GetManifestBuilderConfig returns the manifest bundle config.
func (r *ManifestBuilderRef) GetManifestBuilderConfig() *ManifestBuilderConfig {
	return r.tracker.conf
}

// GetResultPromiseContainer returns the result promise container.
func (r *ManifestBuilderRef) GetResultPromiseContainer() *promise.PromiseContainer[*ManifestBuilderResult] {
	return r.tracker.resultPromiseCtr
}

// refreshStatus republishes the builder's status with the build targets
// recorded for it.
func (r *ManifestBuilderRef) refreshStatus() {
	r.tracker.refreshManifestBuilderStatusMeta()
}

// Release releases the reference.
func (r *ManifestBuilderRef) Release() {
	r.ref.Release()
}

// ReleaseAfter releases the reference after delay or when ctx is canceled.
// A non-positive delay or canceled ctx releases the reference immediately.
func (r *ManifestBuilderRef) ReleaseAfter(ctx context.Context, delay time.Duration) {
	// Release immediately when no retention window remains.
	if delay <= 0 || ctx.Err() != nil {
		r.Release()
		return
	}

	// Start only a timer when ctx cannot be canceled.
	if ctx.Done() == nil {
		time.AfterFunc(delay, r.Release)
		return
	}

	// The timer owns release unless cancellation stops it first. A short
	// timer can fire before AfterFunc has returned its unregister function.
	var registered sync.WaitGroup
	var unregister func() bool
	registered.Add(1)
	timer := time.AfterFunc(delay, func() {
		registered.Wait()
		unregister()
		r.Release()
	})
	unregister = context.AfterFunc(ctx, func() {
		if timer.Stop() {
			r.Release()
		}
	})
	registered.Done()
}
