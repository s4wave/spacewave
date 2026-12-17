//go:build !js

package bldr_plugin_compiler_js_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/configset"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_manifest_builder_controller "github.com/s4wave/spacewave/bldr/manifest/builder/controller"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_plugin_compiler_js "github.com/s4wave/spacewave/bldr/plugin/compiler/js"
	"github.com/s4wave/spacewave/bldr/testbed"
	bldr_web_bundler "github.com/s4wave/spacewave/bldr/web/bundler"
	bldr_web_bundler_vite_compiler "github.com/s4wave/spacewave/bldr/web/bundler/vite/compiler"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	"github.com/sirupsen/logrus"
)

// TestPluginCompilerJsDropsStaleWebPkgs builds one plugin's manifest twice in
// one working path, the second time without a web package the first provided.
// The second manifest must not ship the removed package's output from the
// first build's assets, and must keep the package it still provides.
func TestPluginCompilerJsDropsStaleWebPkgs(t *testing.T) {
	// Bound the test and build the testbed. No plugin runs, so no host is
	// loaded: the test reads the committed assets.
	ctx, ctxCancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer ctxCancel()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.BuildTestbedWithSchedulerConfig(ctx, le, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Register the compiler, builder and Vite factories.
	b := tb.GetBus()
	tb.AddFactory(bldr_plugin_compiler_js.NewFactory(b))
	tb.AddFactory(bldr_manifest_builder_controller.NewFactory(b))
	tb.AddFactory(bldr_web_bundler_vite_compiler.NewFactory(b))

	// Share one working path under the package, so module resolution finds
	// the repository's node_modules, between both builds.
	testDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	workingPath, err := os.MkdirTemp(testDir, ".test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workingPath) })
	distSrcPath := filepath.Join(testDir, "../../../..")

	// Build the manifest providing both packages, then providing one.
	first := buildWebPkgsManifest(ctx, t, le, tb, workingPath, distSrcPath, []string{"sonner", "react"})
	if want := []string{"react", "sonner"}; !slices.Equal(first, want) {
		t.Fatalf("first manifest ships packages %v, want %v", first, want)
	}
	second := buildWebPkgsManifest(ctx, t, le, tb, workingPath, distSrcPath, []string{"sonner"})
	if want := []string{"sonner"}; !slices.Equal(second, want) {
		t.Fatalf("second manifest ships packages %v, want %v: the removed package's output stayed in the assets", second, want)
	}
}

// buildWebPkgsManifest builds a plugin manifest that provides the web
// packages ids in workingPath and returns the top-level package directories
// under bldr-web-pkgs in the committed manifest's assets, sorted.
func buildWebPkgsManifest(
	ctx context.Context,
	t *testing.T,
	le *logrus.Entry,
	tb *testbed.Testbed,
	workingPath, distSrcPath string,
	ids []string,
) []string {
	// Configure the compiler with a backend module, which builds web packages
	// through Vite, and the packages to provide.
	t.Helper()
	var webPkgs []*bldr_web_bundler.WebPkgRefConfig
	for _, id := range ids {
		webPkgs = append(webPkgs, &bldr_web_bundler.WebPkgRefConfig{Id: id})
	}
	jsCompilerConf, err := configset_proto.NewControllerConfig(configset.NewControllerConfig(
		1,
		&bldr_plugin_compiler_js.Config{
			WebPkgs: webPkgs,
			Modules: []*bldr_plugin_compiler_js.JsModule{{
				Kind:       bldr_plugin_compiler_js.JsModuleKind_JS_MODULE_KIND_BACKEND,
				Path:       "./bldr/plugin/host/wazero-quickjs/plugin-quickjs_test.ts",
				Entrypoint: true,
			}},
		},
	), false)
	if err != nil {
		t.Fatal(err)
	}

	// Build the manifest with a builder controller on the shared working path.
	manifestMeta := bldr_manifest.NewManifestMeta("test-plugin", bldr_manifest.BuildType_DEV, bldr_platform.PlatformID_JS, 1)
	builderConf := bldr_manifest_builder_controller.NewConfig(
		&bldr_manifest_builder.BuilderConfig{
			ProjectId:      "test-plugin",
			ManifestMeta:   manifestMeta,
			EngineId:       tb.GetWorldEngineID(),
			PeerId:         tb.GetVolume().GetPeerID().String(),
			LinkObjectKeys: []string{tb.GetPluginHostObjKey()},
			DistSourcePath: distSrcPath,
			WorkingPath:    workingPath,
			SourcePath:     distSrcPath,
		},
		jsCompilerConf,
		nil,
		true,
		nil,
	)
	builderCtrl, _, ctrlRef, err := loader.WaitExecControllerRunningTyped[*bldr_manifest_builder_controller.Controller](
		ctx,
		tb.GetBus(),
		resolver.NewLoadControllerWithConfig(builderConf),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer ctrlRef.Release()
	result, err := builderCtrl.GetResultPromise().Await(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Check the committed manifest's assets out to a directory.
	outAssets := t.TempDir()
	_, err = bldr_manifest_world.CheckoutManifest(
		ctx,
		le,
		tb.GetWorldEngine().AccessWorldState,
		result.GetManifestRef().GetManifestRef(),
		"",
		outAssets,
		unixfs_sync.DeleteMode_DeleteMode_DURING,
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	// List the package directories, which a scope such as @aptre holds one
	// level down.
	var pkgs []string
	pkgsDir := filepath.Join(outAssets, bldr_plugin.PluginAssetsWebPkgsDir)
	entries, err := os.ReadDir(pkgsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		pkgs = append(pkgs, entry.Name())
	}
	slices.Sort(pkgs)
	return pkgs
}
