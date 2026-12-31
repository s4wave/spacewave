//go:build !js

package bldr_manifest_builder_controller

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	"github.com/s4wave/spacewave/bldr/testbed"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/sirupsen/logrus"
)

// incrementalBuilder builds a parent from main.txt and a child from child.txt.
// Like the plugin compiler, the parent reuses its previous output of main.txt
// when it rebuilds without a changed file. An input saying "broken" fails.
type incrementalBuilder struct {
	*bus.BusController[*testStartupCacheBuilderConfig]
	h *incrementalHarness
}

// Execute does nothing.
func (b *incrementalBuilder) Execute(context.Context) error { return nil }

// SupportsStartupManifestCache allows reusing results.
func (b *incrementalBuilder) SupportsStartupManifestCache() bool { return true }

// GetSupportedPlatforms supports every platform.
func (b *incrementalBuilder) GetSupportedPlatforms() []string { return nil }

// BuildManifest builds the parent or the child, naming the inputs in the ref.
func (b *incrementalBuilder) BuildManifest(
	ctx context.Context,
	args *bldr_manifest_builder.BuildManifestArgs,
	host bldr_manifest_builder.BuildManifestHost,
) (*bldr_manifest_builder.BuilderResult, error) {
	// Build the child from its own input.
	conf := args.GetBuilderConfig()
	meta := conf.GetManifestMeta().CloneVT()
	input, output := "child.txt", ""
	if strings.HasSuffix(meta.GetManifestId(), "-child") {
		b.h.childBuilds.Add(1)
		text, err := b.h.read(input)
		if err != nil {
			return nil, err
		}
		output = text
	} else {
		// Build the child first, then read or reuse the parent's input.
		b.h.parentBuilds.Add(1)
		input = "main.txt"
		child, err := host.BuildSubManifest(ctx, "child", &bldr_project.ManifestConfig{Builder: newTestBuilderControllerProto(b.h.t)})
		if err != nil {
			return nil, err
		}
		childResult, err := child.Await(ctx)
		if err != nil {
			return nil, err
		}
		prev := args.GetPrevBuilderResult().GetManifestRef().GetManifestRef().GetBucketId()
		text, _, _ := strings.Cut(prev, "+")
		if prev == "" || len(args.GetChangedFiles()) != 0 {
			if text, err = b.h.read(input); err != nil {
				return nil, err
			}
		}
		if hold := b.h.hold.Swap(nil); hold != nil {
			close(*hold)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		output = text + "+" + childResult.GetManifestRef().GetManifestRef().GetBucketId()
	}
	return bldr_manifest_builder.NewBuilderResult(
		bldr_manifest.NewManifest(meta, "dist/demo"),
		&bucket.ObjectRef{BucketId: output},
		bldr_manifest_builder.NewInputManifest([]string{input}, nil),
	), nil
}

// incrementalHarness follows one watching incrementalBuilder.
type incrementalHarness struct {
	t      *testing.T
	source string
	// hold makes the next parent build close it and wait to be canceled.
	hold                      atomic.Pointer[chan struct{}]
	parentBuilds, childBuilds atomic.Int32
	// builds holds each delivered build, the error's text for a failed one.
	builds chan string
	// sink records the builder's status.
	sink *recordingLifecycleSink
	// mtx guards result.
	mtx sync.Mutex
	// result is the last successful build.
	result *bldr_manifest_builder.BuilderResult
}

// newIncrementalHarness writes both inputs.
func newIncrementalHarness(t *testing.T, main, child string) *incrementalHarness {
	h := &incrementalHarness{t: t, source: t.TempDir(), builds: make(chan string, 64), sink: newRecordingLifecycleSink()}
	writeSettledFile(t, filepath.Join(h.source, "main.txt"), main)
	writeSettledFile(t, filepath.Join(h.source, "child.txt"), child)
	return h
}

// read returns an input, or an error for a broken one.
func (h *incrementalHarness) read(name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(h.source, name))
	if err == nil && string(data) == "broken" {
		err = errors.Errorf("%s is broken", name)
	}
	return string(data), err
}

// write replaces an input in one step.
func (h *incrementalHarness) write(name, text string) {
	h.t.Helper()
	tmp := filepath.Join(h.t.TempDir(), name)
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(h.source, name)); err != nil {
		h.t.Fatal(err)
	}
}

// start follows a watching builder that starts from cached, and returns a
// function that stops it.
func (h *incrementalHarness) start(cached *bldr_manifest_builder.BuilderResult) func() {
	// Start a new testbed.
	h.t.Helper()
	ctx, cancel := context.WithCancel(h.t.Context())
	tb := h.testbed(ctx)

	// Follow it.
	conf := h.config("demo", cached)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = FollowBuilder(ctx, tb.GetBus(), conf, func(ctrl *Controller) { ctrl.SetManifestBuilderLifecycleSink(h.sink) }, func(result *bldr_manifest_builder.BuilderResult, err error) error {
			if err != nil {
				h.builds <- err.Error()
				return nil
			}
			h.mtx.Lock()
			h.result = result.CloneVT()
			h.mtx.Unlock()
			h.builds <- result.GetManifestRef().GetManifestRef().GetBucketId()
			return nil
		})
	}()
	return func() { cancel(); <-done; tb.Release() }
}

// config configures a watching builder of the parent, or of the child alone.
func (h *incrementalHarness) config(manifestID string, cached *bldr_manifest_builder.BuilderResult) *Config {
	return NewConfig(&bldr_manifest_builder.BuilderConfig{
		ManifestMeta: bldr_manifest.NewManifestMeta(manifestID, bldr_manifest.BuildType_DEV, "desktop/linux/amd64", 1),
		SourcePath:   h.source,
		WorkingPath:  h.t.TempDir(),
	}, newTestBuilderControllerProto(h.t), nil, true, cached)
}

// testbed starts a testbed that has the builder.
func (h *incrementalHarness) testbed(ctx context.Context) *testbed.Testbed {
	h.t.Helper()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	tb, err := testbed.BuildTestbed(ctx, logrus.NewEntry(log))
	if err != nil {
		h.t.Fatal(err)
	}
	tb.AddFactory(NewFactory(tb.GetBus()))
	tb.AddFactory(bus.NewBusControllerFactory(
		tb.GetBus(), testStartupCacheBuilderConfigID, testStartupCacheBuilderConfigID,
		controller.MustParseVersion("0.0.1"), "test incremental builder",
		func() *testStartupCacheBuilderConfig { return &testStartupCacheBuilderConfig{} },
		func(base *bus.BusController[*testStartupCacheBuilderConfig]) (*incrementalBuilder, error) {
			return &incrementalBuilder{BusController: base, h: h}, nil
		},
	))
	return tb
}

// expect waits for a build that says want, and fails on one that says refuse.
func (h *incrementalHarness) expect(want, refuse string) {
	h.t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case got := <-h.builds:
			if strings.Contains(got, want) {
				return
			}
			if refuse != "" && strings.Contains(got, refuse) {
				h.t.Fatalf("build %q used an old input, want %q", got, want)
			}
		case <-timeout:
			h.t.Fatalf("no build of %q", want)
		}
	}
}

// TestRebuildKeepsChangedFiles changes the parent's input, then the child's,
// while no build has used the parent's change yet. Each later build must learn
// of both, and none may pass off the old parent input as the new one.
func TestRebuildKeepsChangedFiles(t *testing.T) {
	// Fail a build of the parent, then change the child.
	h := newIncrementalHarness(t, "a1", "c1")
	defer h.start(nil)()
	h.expect("a1+c1", "")
	h.write("main.txt", "broken")
	h.expect("main.txt is broken", "")
	h.write("child.txt", "c2")
	h.expect("main.txt is broken", "a1+c2")
	h.write("main.txt", "a2")
	h.expect("a2+c2", "a1+c2")

	// Change the child while a build of the parent runs.
	held := make(chan struct{})
	h.hold.Store(&held)
	h.write("main.txt", "a3")
	<-held
	h.write("child.txt", "c3")
	h.expect("a3+c3", "a2+c3")

	// Change both while a build that only the child's change started runs.
	held = make(chan struct{})
	h.hold.Store(&held)
	h.write("child.txt", "c4")
	<-held
	h.write("main.txt", "a4")
	h.write("child.txt", "c5")
	h.expect("a4+c5", "a3+c5")
}

// TestFailedRebuildStaysFailed fails a rebuild and corrects it. The status must
// show the error for as long as the builder waits for the correction.
func TestFailedRebuildStaysFailed(t *testing.T) {
	// Fail, and wait until the builder watches again.
	h := newIncrementalHarness(t, "a1", "c1")
	defer h.start(nil)()
	h.expect("a1+c1", "")
	h.write("main.txt", "broken")
	h.expect("main.txt is broken", "")
	watching := func() ManifestBuilderLifecycleStatus {
		t.Helper()
		for range 500 {
			statuses := h.sink.nonEmptySnapshot()
			if last := statuses[len(statuses)-1]; last.Summary == "watching for changes" {
				return last
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the builder does not watch")
		return ManifestBuilderLifecycleStatus{}
	}
	if got := watching(); got.State != ManifestBuilderLifecycleStateError || got.Error != "main.txt is broken" {
		t.Fatalf("status after a failed build = %+v", got)
	}

	// Correct it.
	h.write("main.txt", "a2")
	h.expect("a2+c1", "")
	if got := watching(); got.State != ManifestBuilderLifecycleStateDone || got.Error != "" {
		t.Fatalf("status after the correction = %+v", got)
	}
}

// TestRebuildAfterFirstFailure corrects an input that failed the first build, of
// the parent or of the child.
func TestRebuildAfterFirstFailure(t *testing.T) {
	for _, name := range []string{"main.txt", "child.txt"} {
		t.Run(name, func(t *testing.T) {
			h := newIncrementalHarness(t, "a1", "c1")
			good, err := h.read(name)
			if err != nil {
				t.Fatal(err)
			}
			h.write(name, "broken")
			defer h.start(nil)()
			h.expect(name+" is broken", "")
			h.write(name, good)
			h.expect("a1+c1", "")
		})
	}
}

// TestFollowRetryingBuilder joins a builder while the loader waits to run it
// again after a failure. Both followers must get the correction.
func TestFollowRetryingBuilder(t *testing.T) {
	// Follow a builder whose only input is broken.
	h := newIncrementalHarness(t, "", "broken")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tb := h.testbed(ctx)
	defer tb.Release()
	conf := h.config("demo-child", nil)
	follow := func() (next func() string) {
		builds, done := make(chan string, 64), make(chan error, 1)
		go func() {
			done <- FollowBuilder(ctx, tb.GetBus(), conf, nil, func(result *bldr_manifest_builder.BuilderResult, err error) error {
				if err != nil {
					builds <- err.Error()
				} else {
					builds <- result.GetManifestRef().GetManifestRef().GetBucketId()
				}
				return nil
			})
		}()
		return func() string {
			t.Helper()
			select {
			case got := <-builds:
				return got
			case err := <-done:
				t.Fatalf("a follower ended: %v", err)
				return ""
			}
		}
	}
	first := follow()
	for range 4 {
		if got := first(); got != "child.txt is broken" {
			t.Fatalf("got %q from a broken input", got)
		}
	}

	// Join it before it runs again, then correct the input.
	second := follow()
	if got := second(); !strings.Contains(got, "child.txt is broken") {
		t.Fatalf("got %q from a broken input", got)
	}
	h.write("child.txt", "c1")
	for _, next := range []func() string{first, second} {
		for next() != "c1" {
		}
	}
}

// TestRebuildAfterCacheHit changes the child of a parent that started from its
// cached result, which builds neither.
func TestRebuildAfterCacheHit(t *testing.T) {
	// Build once, then start from the result.
	h := newIncrementalHarness(t, "a1", "c1")
	stop := h.start(nil)
	h.expect("a1+c1", "")
	stop()
	h.parentBuilds.Store(0)
	h.childBuilds.Store(0)
	defer h.start(h.result)()
	h.expect("a1+c1", "")
	if parent, child := h.parentBuilds.Load(), h.childBuilds.Load(); parent != 0 || child != 0 {
		t.Fatalf("the unchanged start built the parent %d and the child %d times", parent, child)
	}

	// Change the child, then the parent.
	h.write("child.txt", "c2")
	h.expect("a1+c2", "")
	h.write("main.txt", "a2")
	h.expect("a2+c2", "a1")
}
