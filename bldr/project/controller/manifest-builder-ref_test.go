//go:build !js

package bldr_project_controller

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/util/keyed"
)

// newTestManifestBuilderRef creates a keyed ref-counted manifest builder reference for tests.
func newTestManifestBuilderRef(t *testing.T, key string) (*keyed.KeyedRefCount[string, *manifestBuilderTracker], *ManifestBuilderRef) {
	t.Helper()
	builders := keyed.NewKeyedRefCount(func(string) (keyed.Routine, *manifestBuilderTracker) {
		return nil, &manifestBuilderTracker{}
	})
	ref, tracker, _ := builders.AddKeyRef(key)
	return builders, newManifestBuilderRef(ref, tracker)
}

// TestManifestBuilderRefReleaseAfter checks immediate cleanup and racing callbacks.
func TestManifestBuilderRefReleaseAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Zero retention must release synchronously.
		builders, ref := newTestManifestBuilderRef(t, "immediate")
		ref.ReleaseAfter(t.Context(), 0)
		if _, ok := builders.GetKey("immediate"); ok {
			t.Fatal("builder still held")
		}

		// A timer and a cancellation may both become ready on the same tick.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(time.Nanosecond, cancel)
		builders, ref = newTestManifestBuilderRef(t, "race")
		ref.ReleaseAfter(ctx, time.Nanosecond)
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if _, ok := builders.GetKey("race"); ok {
			t.Fatal("builder still held after cancellation and expiry")
		}
	})
}
