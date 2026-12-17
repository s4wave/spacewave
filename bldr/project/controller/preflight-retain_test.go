//go:build !js

package bldr_project_controller

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/configset"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	manifest_builder_controller "github.com/s4wave/spacewave/bldr/manifest/builder/controller"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	"github.com/s4wave/spacewave/bldr/testbed"
	"github.com/sirupsen/logrus"
)

const testRetainPreflightBuilderID = "test/retain-preflight-builder"

// testRetainPreflightConfig configures the test builder for preflight retention.
type testRetainPreflightConfig struct{}

// GetConfigID returns the unique config ID for the test builder.
func (c *testRetainPreflightConfig) GetConfigID() string { return testRetainPreflightBuilderID }

// EqualsConfig reports whether c2 is also a testRetainPreflightConfig.
func (c *testRetainPreflightConfig) EqualsConfig(c2 config.Config) bool {
	_, ok := c2.(*testRetainPreflightConfig)
	return ok
}

// Validate always succeeds for the test builder config.
func (c *testRetainPreflightConfig) Validate() error { return nil }

// SizeVT returns zero for the empty test config.
func (c *testRetainPreflightConfig) SizeVT() int { return 0 }

// MarshalToSizedBufferVT writes zero bytes for the empty test config.
func (c *testRetainPreflightConfig) MarshalToSizedBufferVT([]byte) (int, error) { return 0, nil }

// MarshalVT returns nil for the empty test config.
func (c *testRetainPreflightConfig) MarshalVT() ([]byte, error) { return nil, nil }

// UnmarshalVT accepts any bytes for the empty test config.
func (c *testRetainPreflightConfig) UnmarshalVT([]byte) error { return nil }

// Reset is a no-op for the empty test config.
func (c *testRetainPreflightConfig) Reset() {}

// MarshalJSON encodes the empty test config as an empty JSON object.
func (c *testRetainPreflightConfig) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

// UnmarshalJSON ignores input for the empty test config.
func (c *testRetainPreflightConfig) UnmarshalJSON([]byte) error { return nil }

// testRetainPreflightBuilder commits a tiny manifest reading input.txt.
type testRetainPreflightBuilder struct {
	*bus.BusController[*testRetainPreflightConfig]
	tb         *testbed.Testbed
	buildCalls *atomic.Int32
}

// Execute is a no-op for the test builder.
func (b *testRetainPreflightBuilder) Execute(context.Context) error { return nil }

// SupportsStartupManifestCache reports true for startup cache compatibility.
func (b *testRetainPreflightBuilder) SupportsStartupManifestCache() bool { return true }

// GetSupportedPlatforms supports every platform in the test.
func (b *testRetainPreflightBuilder) GetSupportedPlatforms() []string { return nil }

// BuildManifest commits input.txt into the testbed world and increments buildCalls.
func (b *testRetainPreflightBuilder) BuildManifest(
	ctx context.Context,
	args *bldr_manifest_builder.BuildManifestArgs,
	_ bldr_manifest_builder.BuildManifestHost,
) (*bldr_manifest_builder.BuilderResult, error) {
	b.buildCalls.Add(1)
	builderConf := args.GetBuilderConfig()
	meta := builderConf.GetManifestMeta().CloneVT()
	data, err := os.ReadFile(filepath.Join(builderConf.GetSourcePath(), "input.txt"))
	if err != nil {
		return nil, err
	}
	distDir := filepath.Join(builderConf.GetWorkingPath(), "dist")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(distDir, "demo"), data, 0o755); err != nil {
		return nil, err
	}
	committedManifest, committedRef, err := builderConf.CommitManifestWithPaths(
		ctx, b.GetLogger(), b.tb.GetWorldState(), meta, "demo", distDir, "",
	)
	if err != nil {
		return nil, err
	}
	return bldr_manifest_builder.NewBuilderResult(
		committedManifest,
		committedRef,
		bldr_manifest_builder.NewInputManifest([]string{"input.txt"}, nil),
	), nil
}

// TestBuildAndRetainManifestBuilderConfigsReusedByFetchAndRebuildsOnEdit
// verifies that retaining preflight builders allows runtime FetchManifest to
// reuse the single builder without re-validating or rebuilding, while an input
// edit triggers a rebuild on that retained builder.
func TestBuildAndRetainManifestBuilderConfigsReusedByFetchAndRebuildsOnEdit(t *testing.T) {
	// Set up the testbed, source file, and counting builder factory.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tb, err := testbed.BuildTestbed(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	var buildCalls atomic.Int32
	tb.AddFactory(manifest_builder_controller.NewFactory(tb.GetBus()))
	tb.AddFactory(bus.NewBusControllerFactory(
		tb.GetBus(),
		testRetainPreflightBuilderID,
		testRetainPreflightBuilderID,
		controller.MustParseVersion("0.0.1"),
		"test retain preflight builder",
		func() *testRetainPreflightConfig { return &testRetainPreflightConfig{} },
		func(base *bus.BusController[*testRetainPreflightConfig]) (*testRetainPreflightBuilder, error) {
			return &testRetainPreflightBuilder{
				BusController: base,
				tb:            tb,
				buildCalls:    &buildCalls,
			}, nil
		},
	))

	sourcePath := t.TempDir()
	inputPath := filepath.Join(sourcePath, "input.txt")
	if err := os.WriteFile(inputPath, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	builderProto, err := configset_proto.NewControllerConfig(
		configset.NewControllerConfig(1, &testRetainPreflightConfig{}),
		false,
	)
	if err != nil {
		t.Fatal(err)
	}
	projectConfig := &bldr_project.ProjectConfig{
		Id: "retain-preflight",
		Manifests: map[string]*bldr_project.ManifestConfig{
			"demo": {
				Rev:     1,
				Builder: builderProto,
			},
		},
		Remotes: map[string]*bldr_project.RemoteConfig{
			"devtool": {
				EngineId:  tb.GetWorldEngineID(),
				ObjectKey: tb.GetPluginHostObjKey(),
				PeerId:    tb.GetVolume().GetPeerID().String(),
			},
		},
	}

	// Start the project controller with watch enabled.
	conf := NewConfig(sourcePath, sourcePath, projectConfig, true, false)
	conf.FetchManifestRemote = "devtool"
	ctrl := NewController(tb.GetLogger(), tb.GetBus(), conf)
	releaseCtrl, err := tb.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseCtrl()

	// Run preflight and retain the builder reference.
	preflightConf := NewManifestBuilderConfig("demo", "dev", "desktop/linux/amd64", "devtool")
	preflightRefs, _, releasePreflight, err := ctrl.BuildAndRetainManifestBuilderConfigs(ctx, []*ManifestBuilderConfig{preflightConf})
	if err != nil {
		t.Fatal(err)
	}
	defer releasePreflight()
	if len(preflightRefs) != 1 {
		t.Fatalf("preflightRefs len = %d, want 1", len(preflightRefs))
	}
	if got := buildCalls.Load(); got != 1 {
		t.Fatalf("after preflight buildCalls = %d, want 1", got)
	}

	// FetchManifest for the same tuple must reuse the retained builder with zero extra builds.
	fetchedRef, remoteRef, err := ctrl.AddFetchManifestBuilderRef(
		ctx,
		bldr_manifest.NewManifestMeta("demo", bldr_manifest.BuildType_DEV, "desktop/linux/amd64", 0),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer fetchedRef.Release()
	defer remoteRef.Release()
	fetchedResult, err := fetchedRef.GetResultPromiseContainer().Await(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !fetchedResult.GetBuilderResult().GetManifestRef().GetManifestRef().EqualVT(preflightRefs[0].GetManifestRef()) {
		t.Fatal("fetched manifest ref did not match retained preflight ref")
	}
	if got := buildCalls.Load(); got != 1 {
		t.Fatalf("after runtime fetch buildCalls = %d, want 1 (reused preflight builder)", got)
	}

	// Edit input.txt and require the retained watching builder to rebuild and publish a new ref.
	firstPromise, waitCh := fetchedRef.GetResultPromiseContainer().GetPromise()
	if err := os.WriteFile(inputPath, []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for rebuild after input edit (buildCalls=%d)", buildCalls.Load())
		case <-waitCh:
		}
		p, nextWait := fetchedRef.GetResultPromiseContainer().GetPromise()
		waitCh = nextWait
		if p == firstPromise || p == nil {
			continue
		}
		nextResult, awaitErr := p.Await(ctx)
		if awaitErr != nil {
			t.Fatal(awaitErr)
		}
		if !nextResult.GetBuilderResult().GetManifestRef().GetManifestRef().EqualVT(preflightRefs[0].GetManifestRef()) {
			break
		}
	}
	if got := buildCalls.Load(); got < 2 {
		t.Fatalf("after input edit buildCalls = %d, want >= 2", got)
	}
}
