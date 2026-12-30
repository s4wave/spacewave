//go:build !js

package bldr_project_controller

import (
	"context"

	"strings"

	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/controllerbus/bus/inmem"
	"github.com/aperturerobotics/controllerbus/directive"
	directive_controller "github.com/aperturerobotics/controllerbus/directive/controller"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/promise"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// fetchManifestLifetimeHarness wires a project controller with observable
// builder and remote lifetimes inside a synctest bubble.
type fetchManifestLifetimeHarness struct {
	// bus dispatches FetchManifest directives to ctrl.
	bus *inmem.Bus
	// ctrl is the project controller under test.
	ctrl *Controller
	// resultPromiseCtr publishes builder results to the resolver.
	resultPromiseCtr *promise.PromiseContainer[*ManifestBuilderResult]
}

// newFetchManifestLifetimeHarness constructs a harness for testing FetchManifest retention.
func newFetchManifestLifetimeHarness(t *testing.T, watch bool) *fetchManifestLifetimeHarness {
	// Build a minimal project config with one manifest and one remote.
	t.Helper()
	logger := logrus.New()
	logger.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(logger)
	projectConf := &bldr_project.ProjectConfig{
		Id: "fetch-manifest-lifetime",
		Manifests: map[string]*bldr_project.ManifestConfig{
			"demo": {},
		},
		Remotes: map[string]*bldr_project.RemoteConfig{
			"devtool": {
				ObjectKey: "host",
			},
		},
	}
	ctrlConf := NewConfig("", "", projectConf, watch, false)
	ctrlConf.FetchManifestRemote = "devtool"

	// Wire the controller onto an in-memory directive controller bus.
	dc := directive_controller.NewController(t.Context(), le)
	ctrl := NewController(le, inmem.NewBus(dc), ctrlConf)
	removeHandler, err := dc.AddHandler(ctrl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(removeHandler)

	// Install observable keyed registries for the remote and manifest builder.
	h := &fetchManifestLifetimeHarness{
		bus:              inmem.NewBus(dc),
		ctrl:             ctrl,
		resultPromiseCtr: promise.NewPromiseContainer[*ManifestBuilderResult](),
	}
	ctrl.remotes = keyed.NewKeyedRefCount(func(key string) (keyed.Routine, *remoteTracker) {
		var eng world.Engine
		resPromise := promise.NewPromise[*world.Engine]()
		resPromise.SetResult(&eng, nil)
		tr := &remoteTracker{
			le:            le,
			remoteID:      key,
			remote:        projectConf.GetRemotes()[key],
			resultPromise: promise.NewPromiseContainer[*world.Engine](),
		}
		tr.resultPromise.SetPromise(resPromise)
		return func(ctx context.Context) error {
			<-ctx.Done()
			return nil
		}, tr
	})
	ctrl.manifestBuilders = keyed.NewKeyedRefCount(func(key string) (keyed.Routine, *manifestBuilderTracker) {
		conf, _ := UnmarshalManifestBuilderConfigB58(key)
		tr := &manifestBuilderTracker{
			le:               le,
			publisher:        &ctrl.publisher,
			conf:             conf,
			resultPromiseCtr: h.resultPromiseCtr,
		}
		return func(ctx context.Context) error {
			<-ctx.Done()
			return nil
		}, tr
	})

	// Run both registries inside the same test scope.
	ctrl.remotes.SetContext(t.Context(), true)
	ctrl.manifestBuilders.SetContext(t.Context(), true)
	return h
}

// newFetchManifestDirective builds a FetchManifest directive for the demo manifest.
func newFetchManifestDirective() bldr_manifest.FetchManifest {
	return bldr_manifest.NewFetchManifest(
		"demo",
		[]bldr_manifest.BuildType{bldr_manifest.BuildType_DEV},
		[]string{"web/js/wasm"},
		0,
	)
}

// newFetchManifestBuilderResult constructs a ManifestBuilderResult for demo at rev.
func newFetchManifestBuilderResult(rev uint64) *ManifestBuilderResult {
	meta := bldr_manifest.NewManifestMeta("demo", bldr_manifest.BuildType_DEV, "web/js/wasm", rev)
	return &ManifestBuilderResult{
		BuilderResult: bldr_manifest_builder.NewBuilderResult(
			bldr_manifest.NewManifest(meta, "dist/demo"),
			&bucket.ObjectRef{BucketId: "demo"},
			bldr_manifest_builder.NewInputManifest(nil, nil),
		),
	}
}

// TestFetchManifestOneShot checks the retention deadline and early withdrawal.
func TestFetchManifestOneShot(t *testing.T) {
	for _, end := range []string{"expiry", "cancel"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Publish one manifest through the real directive handler.
				h := newFetchManifestLifetimeHarness(t, false)
				result := promise.NewPromise[*ManifestBuilderResult]()
				result.SetResult(newFetchManifestBuilderResult(1), nil)
				h.resultPromiseCtr.SetPromise(result)
				di, ref, err := h.bus.AddDirective(t.Context(), newFetchManifestDirective(), nil)
				if err != nil {
					t.Fatal(err)
				}
				closeRequest := func() { ref.Release(); di.CloseIfUnreferenced(false) }
				synctest.Wait()

				// Only the builder stays alive, until cancellation or expiry.
				time.Sleep(manifestBuilderRetainAfterFetch - time.Nanosecond)
				synctest.Wait()
				if len(h.ctrl.remotes.GetKeys()) != 0 || len(h.ctrl.manifestBuilders.GetKeys()) != 1 {
					t.Fatal("expected only the builder to remain")
				}
				if end == "cancel" {
					closeRequest()
				} else {
					defer closeRequest()
					time.Sleep(time.Nanosecond)
				}
				synctest.Wait()
				if len(h.ctrl.manifestBuilders.GetKeys()) != 0 {
					t.Fatal("builder still held")
				}
			})
		})
	}
}

// TestFetchManifestWatchWithdrawsOnError checks that watch
// mode withdraws stale values on rebuild, propagates errors, and releases immediately.
func TestFetchManifestWatchWithdrawsOnError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Start a watched FetchManifest directive and observe value additions and removals.
		h := newFetchManifestLifetimeHarness(t, true)
		added := make(chan struct{}, 4)
		removed := make(chan struct{}, 4)
		cb := directive.NewTypedCallbackHandler(
			func(directive.TypedAttachedValue[*bldr_manifest.FetchManifestValue]) { added <- struct{}{} },
			func(directive.TypedAttachedValue[*bldr_manifest.FetchManifestValue]) { removed <- struct{}{} },
			nil,
			nil,
		)
		di, ref, err := h.bus.AddDirective(t.Context(), newFetchManifestDirective(), cb)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			ref.Release()
			di.CloseIfUnreferenced(false)
		}()
		errCh := make(chan error, 1)
		removeCb := di.AddIdleCallback(func(isIdle bool, errs []error) {
			if isIdle && len(errs) != 0 {
				select {
				case errCh <- errs[0]:
				default:
				}
			}
		})
		defer removeCb()

		// Publish an initial build result and confirm both refs stay held in watch mode.
		firstPromise := promise.NewPromise[*ManifestBuilderResult]()
		firstPromise.SetResult(newFetchManifestBuilderResult(1), nil)
		h.resultPromiseCtr.SetPromise(firstPromise)
		synctest.Wait()
		if len(added) != 1 || len(removed) != 0 {
			t.Fatalf("after first result added=%d removed=%d, want 1 and 0", len(added), len(removed))
		}
		if len(h.ctrl.manifestBuilders.GetKeys()) != 1 || len(h.ctrl.remotes.GetKeys()) != 1 {
			t.Fatal("watch mode did not retain both builder and remote after first result")
		}

		// Replace the promise to trigger withdrawal of the previous manifest value.
		secondPromise := promise.NewPromise[*ManifestBuilderResult]()
		h.resultPromiseCtr.SetPromise(secondPromise)
		synctest.Wait()
		if len(removed) != 1 {
			t.Fatalf("after promise replacement removed=%d, want 1", len(removed))
		}

		// Fail the replacement promise and confirm immediate cleanup.
		watchErr := errors.New("watch rebuild failed")
		secondPromise.SetResult(nil, watchErr)
		synctest.Wait()
		var gotErr error
		select {
		case gotErr = <-errCh:
		default:
		}
		if gotErr == nil || !strings.Contains(gotErr.Error(), watchErr.Error()) {
			t.Fatalf("directive error = %v, want %q", gotErr, watchErr)
		}
		if keys := h.ctrl.manifestBuilders.GetKeys(); len(keys) != 0 {
			t.Fatalf("builder stayed retained after watch error: %v", keys)
		}
		if keys := h.ctrl.remotes.GetKeys(); len(keys) != 0 {
			t.Fatalf("remote stayed retained after watch error: %v", keys)
		}
	})
}
