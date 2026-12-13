//go:build !js

package resource_testbed

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-billy/v6/memfs"
	billy_util "github.com/go-git/go-billy/v6/util"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bldr_plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	plugin_host_wazero_quickjs "github.com/s4wave/spacewave/bldr/plugin/host/wazero-quickjs"
	resource "github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/bldr/testbed"
	bldr_web_bundler_rolldown "github.com/s4wave/spacewave/bldr/web/bundler/rolldown"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	world_block_engine "github.com/s4wave/spacewave/db/world/block/engine"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	s4wave_layout_world "github.com/s4wave/spacewave/sdk/layout/world"
	s4wave_unixfs_world "github.com/s4wave/spacewave/sdk/unixfs/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	objecttype_controller "github.com/s4wave/spacewave/sdk/world/objecttype/controller"
	"github.com/s4wave/spacewave/testbed/reporoot"
	"github.com/sirupsen/logrus"
)

// SetupResourceClient creates pipes, muxed connections, and a resource client
// for testing.
// Returns the resource client and a cleanup function.
func SetupResourceClient(ctx context.Context, t testing.TB, tb *world_testbed.Testbed) (*resource_client.Client, func()) {
	return SetupResourceClientWrapped(ctx, t, tb, nil)
}

// SetupResourceClientWrapped is SetupResourceClient with the resource service
// client wrapped as SetupResourceClientWithService describes.
func SetupResourceClientWrapped(
	ctx context.Context,
	t testing.TB,
	tb *world_testbed.Testbed,
	wrap func(resource.SRPCResourceServiceClient) resource.SRPCResourceServiceClient,
) (*resource_client.Client, func()) {
	// Reuse the testbed logger when present, falling back to the quiet default.
	le := resolveTestbedLogger(tb)

	// Serve the testbed resource server as the root.
	testbedResource := NewTestbedResourceServer(ctx, le, tb.Bus, tb.Volume.GetID(), tb.BucketId)
	return SetupResourceClientWithService(ctx, t, testbedResource.GetMux(), wrap)
}

// SetupResourceClientWithRoot creates pipes, muxed connections, and a resource
// client whose root resource is served by root.
// Returns the resource client and a cleanup function.
func SetupResourceClientWithRoot(ctx context.Context, t testing.TB, root srpc.Invoker) (*resource_client.Client, func()) {
	return SetupResourceClientWithService(ctx, t, root, nil)
}

// SetupResourceClientWithService creates a resource client whose root
// resource is served by root, sending its calls through the service client
// wrap returns, such as one that counts them. A nil wrap uses the service
// client as is. Returns the resource client and a cleanup function.
func SetupResourceClientWithService(
	ctx context.Context,
	t testing.TB,
	root srpc.Invoker,
	wrap func(resource.SRPCResourceServiceClient) resource.SRPCResourceServiceClient,
) (*resource_client.Client, func()) {
	// Create pipes for in-memory communication
	clientPipe, serverPipe := net.Pipe()

	// Create a client muxed connection
	clientMp, err := srpc.NewMuxedConn(clientPipe, true, nil)
	if err != nil {
		t.Fatal(err.Error())
	}
	srpcClient := srpc.NewClientWithMuxedConn(clientMp)

	// Create a server mux
	mux := srpc.NewMux()
	server := srpc.NewServer(mux)

	// Serve root as the root resource
	resourceServer := resource_server.NewResourceServer(root, "")
	err = resourceServer.Register(mux)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Start the server
	serverMp, err := srpc.NewMuxedConn(serverPipe, false, nil)
	if err != nil {
		t.Fatal(err.Error())
	}
	go func() {
		_ = server.AcceptMuxedConn(ctx, serverMp)
	}()

	// Create a resource client
	resourceServiceClient := resource.NewSRPCResourceServiceClient(srpcClient)
	if wrap != nil {
		resourceServiceClient = wrap(resourceServiceClient)
	}
	resClient, err := resource_client.NewClient(ctx, resourceServiceClient)
	if err != nil {
		clientPipe.Close()
		serverPipe.Close()
		t.Fatal(err.Error())
	}

	// Provide cleanup for the resource client and both pipe endpoints.
	cleanup := func() {
		resClient.Release()
		clientPipe.Close()
		serverPipe.Close()
	}

	return resClient, cleanup
}

// resolveTestbedLogger returns tb's logger when present or constructs the
// quiet default testbed logger.
func resolveTestbedLogger(tb *world_testbed.Testbed) *logrus.Entry {
	if tb != nil && tb.Logger != nil {
		return tb.Logger
	}
	return world_testbed.NewDefaultLogger()
}

// SetupTestbedWithClient creates a hydra testbed and a resource client for
// testing.
// Returns the testbed, resource client, and a cleanup function.
func SetupTestbedWithClient(ctx context.Context, t testing.TB, opts ...world_testbed.Option) (*world_testbed.Testbed, *resource_client.Client, func()) {
	// Create a hydra world testbed.
	tb, err := world_testbed.Default(ctx, opts...)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Set up the resource client
	resClient, clientCleanup := SetupResourceClient(ctx, t, tb)

	// Provide cleanup for the client and its World testbed.
	cleanup := func() {
		clientCleanup()
		tb.Release()
	}

	return tb, resClient, cleanup
}

// TestbedWithQuickJS wraps a bldr testbed with a QuickJS plugin host and
// resource server setup.
type TestbedWithQuickJS struct {
	// Testbed is the underlying bldr testbed.
	Testbed *testbed.Testbed
	// Bus is the controller bus.
	Bus bus.Bus
	// resourceServer is the testbed resource server.
	resourceServer *TestbedResourceServer
	// VolumeID is the volume ID used for world engines.
	VolumeID string
	// BucketID is the bucket ID used for world engines.
	BucketID string
	// Logger is the logger entry.
	Logger *logrus.Entry
	// QuickJSHost is the QuickJS plugin host controller.
	QuickJSHost *plugin_host_wazero_quickjs.Controller
	// QuickJSHostRef is the reference to release.
	QuickJSHostRef directive.Reference
	// ObjectTypeCtrlRelease releases the ObjectType controller.
	ObjectTypeCtrlRelease func()
}

// Release releases the testbed and all associated resources.
func (t *TestbedWithQuickJS) Release() {
	// Detach the object type controller from the testbed bus.
	if t.ObjectTypeCtrlRelease != nil {
		t.ObjectTypeCtrlRelease()
	}

	// Release the QuickJS host controller reference.
	if t.QuickJSHostRef != nil {
		t.QuickJSHostRef.Release()
	}

	// Release the underlying builder testbed.
	t.Testbed.Release()
}

// SetupTestbedWithQuickJS creates a testbed with a QuickJS plugin host and
// resource server. The testbed is useful for e2e tests that need to run
// TypeScript code via QuickJS.
//
// Returns the configured testbed and an error if setup fails.
func SetupTestbedWithQuickJS(ctx context.Context, le *logrus.Entry) (*TestbedWithQuickJS, error) {
	// Fall back to the quiet default logger when the caller omitted one.
	if le == nil {
		le = world_testbed.NewDefaultLogger()
	}

	// Create a testbed.
	tb, err := testbed.BuildTestbed(ctx, le)
	if err != nil {
		return nil, err
	}

	// Access the testbed bus for controller construction.
	b := tb.GetBus()

	// Add the QuickJS plugin host factory
	tb.AddFactory(plugin_host_wazero_quickjs.NewFactory(b))

	// Add the world engine factory
	tb.AddFactory(world_block_engine.NewFactory(b))

	// Create the testbed resource server
	volumeID := tb.GetVolumeID()
	bucketID := "testbed-bucket"
	testbedResourceServer := NewTestbedResourceServer(
		ctx,
		le,
		b,
		volumeID,
		bucketID,
	)

	// Create a root resource mux and register the testbed resource server
	// with the mux
	rootResourceMux := srpc.NewMux()
	if err := testbedResourceServer.Register(rootResourceMux); err != nil {
		tb.Release()
		return nil, err
	}

	// Register the testbed resource service directly on the testbed bus
	// mux. The registration lets the QuickJS plugin call
	// TestbedResourceService via the bus's RPC fallback invoker, bypassing
	// the plugin host's own resource server (which has a different root
	// resource).
	if err := testbedResourceServer.Register(tb.GetMux()); err != nil {
		tb.Release()
		return nil, err
	}

	// load the plugin host
	quickjsHost, _, quickjsHostRef, err := loader.WaitExecControllerRunningTyped[*plugin_host_wazero_quickjs.Controller](
		ctx,
		tb.GetBus(),
		resolver.NewLoadControllerWithConfig(plugin_host_wazero_quickjs.NewConfig()),
		nil,
	)
	if err != nil {
		tb.Release()
		return nil, err
	}

	// Register the ObjectType controller with known types
	objectTypes := map[string]objecttype.ObjectType{
		s4wave_layout_world.ObjectLayoutTypeID: s4wave_layout_world.ObjectLayoutType,
		s4wave_unixfs_world.UnixFSTypeID:       s4wave_unixfs_world.UnixFSType,
	}
	lookupFunc := func(ctx context.Context, typeID string) (objecttype.ObjectType, error) {
		return objectTypes[typeID], nil
	}
	objectTypeCtrl := objecttype_controller.NewController(lookupFunc)
	objectTypeCtrlRelease, err := tb.AddController(ctx, objectTypeCtrl, nil)
	if err != nil {
		quickjsHostRef.Release()
		tb.Release()
		return nil, err
	}

	return &TestbedWithQuickJS{
		Testbed:               tb,
		Bus:                   b,
		resourceServer:        testbedResourceServer,
		VolumeID:              volumeID,
		BucketID:              bucketID,
		Logger:                le,
		QuickJSHost:           quickjsHost,
		QuickJSHostRef:        quickjsHostRef,
		ObjectTypeCtrlRelease: objectTypeCtrlRelease,
	}, nil
}

// WaitForTestResult waits for the running QuickJS test to report its outcome.
func (t *TestbedWithQuickJS) WaitForTestResult(ctx context.Context) (bool, string, error) {
	return t.resourceServer.WaitForTestResult(ctx)
}

// LoadQuickJSPlugin loads a QuickJS plugin with the given script contents.
// Calls QuickJSHost.ExecutePlugin directly (bypassing the scheduler) so the
// testbed's ResourceServer is used as the plugin's resource root.
// Returns a release function.
func (t *TestbedWithQuickJS) LoadQuickJSPlugin(
	ctx context.Context,
	pluginID string,
	scriptContents string,
) (directive.Reference, error) {
	// Choose the QuickJS platform and script path for the plugin.
	platformID := t.QuickJSHost.GetPlatformId()
	scriptPath := pluginID + ".js"

	// Create a plugin manifest
	assetsFS, distFS := memfs.New(), memfs.New()
	nowTs := timestamppb.Now()
	err := billy_util.WriteFile(distFS, scriptPath, []byte(scriptContents), 0o644)
	if err != nil {
		return nil, err
	}

	// Publish the script as a manifest for the QuickJS host.
	manifestID := pluginID
	manifestMeta := bldr_manifest.NewManifestMeta(manifestID, bldr_manifest.BuildType_DEV, platformID, 1)
	manifest, manifestRef, err := t.Testbed.CreateManifestWithBilly(ctx, manifestMeta, scriptPath, distFS, assetsFS, nowTs)
	if err != nil {
		return nil, err
	}

	// Build a host mux for the plugin with the testbed's resource server.
	// The host mux ensures the plugin's ResourceService root is the
	// testbed's TestbedResourceService, not the default pluginHostRoot.
	hostMux := srpc.NewMux(bifrost_rpc.NewInvoker(t.Bus, bldr_plugin.PluginServerID(pluginID, ""), true))

	// Register the testbed's resource server on the plugin's host mux.
	rootResourceMux := srpc.NewMux()
	if err := t.resourceServer.Register(rootResourceMux); err != nil {
		return nil, err
	}
	resourceSrv := resource_server.NewResourceServer(rootResourceMux, "")
	if err := resourceSrv.Register(hostMux); err != nil {
		return nil, err
	}

	// Register the plugin host service for GetPluginInfo etc.
	manifestSnapshot := &bldr_manifest.ManifestSnapshot{Manifest: manifest, ManifestRef: manifestRef.GetManifestRef()}
	pluginHostSrv := bldr_plugin_host.NewPluginHostServer(ctx, t.Bus, t.Logger, bldr_plugin_host.PluginHostServerConfig{
		PluginID:         pluginID,
		ManifestSnapshot: manifestSnapshot,
	})
	_ = bldr_plugin.SRPCRegisterPluginHost(hostMux, pluginHostSrv)

	// Convert billy FS handles to unixfs handles for ExecutePlugin.
	distCursor := unixfs_billy.NewBillyFSCursor(distFS, "/")
	distRef, err := unixfs.NewFSHandle(distCursor)
	if err != nil {
		return nil, err
	}

	// Prepare the plugin assets filesystem handle.
	assetsCursor := unixfs_billy.NewBillyFSCursor(assetsFS, "/")
	assetsRef, err := unixfs.NewFSHandle(assetsCursor)
	if err != nil {
		distRef.Release()
		return nil, err
	}

	// Execute the plugin directly via the QuickJS host.
	pluginCtx, pluginCancel := context.WithCancel(ctx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- t.QuickJSHost.ExecutePlugin(
			pluginCtx,
			pluginID,
			"",
			"",
			manifestRef.GetManifestRef().GetRootRef().GetHash().MarshalString(),
			scriptPath,
			distRef,
			assetsRef,
			hostMux,
			func(client srpc.Client) error { return nil },
		)
	}()

	// Return a reference that cancels the plugin on release.
	return &pluginRelease{
		cancel:    pluginCancel,
		distRef:   distRef,
		assetsRef: assetsRef,
		doneCh:    doneCh,
	}, nil
}

// pluginRelease implements directive.Reference for plugin lifecycle cleanup.
type pluginRelease struct {
	cancel    context.CancelFunc
	distRef   *unixfs.FSHandle
	assetsRef *unixfs.FSHandle
	doneCh    <-chan error
}

// Release cancels the plugin, releases its dist and assets handles, and waits
// for it to exit.
func (p *pluginRelease) Release() {
	p.cancel()
	p.distRef.Release()
	p.assetsRef.Release()
	<-p.doneCh
}

// RunTypeScriptTest builds a wrapper around a TypeScript test file and runs
// the wrapper in QuickJS.
//
// The test file should export a default async function with signature:
//
//	export default async function main(
//	  backendAPI: BackendAPI,
//	  abortSignal: AbortSignal,
//	  testbedRoot: TestbedRoot,
//	)
//
// The wrapper automatically sets up the resources client, testbed root, and
// reports test results via MarkTestResult. RunTypeScriptTest is the recommended
// way to run TypeScript E2E tests.
//
// Example test file (my-test.ts):
//
//	import type { BackendAPI } from '@aptre/bldr-sdk'
//	import type { TestbedRoot } from '../../../sdk/testbed/testbed.js'
//
//	export default async function main(
//	  backendAPI: BackendAPI,
//	  abortSignal: AbortSignal,
//	  testbedRoot: TestbedRoot,
//	) {
//	  // Create a world engine
//	  using engine = await testbedRoot.createWorld('my-engine')
//
//	  // Do your test logic here
//	  const ws = engine.asWorldState()
//	  using obj = await ws.createObject('test-key', {})
//	  console.log('Test passed!')
//	}
//
// Usage in Go test:
//
//	func TestMyFeature(t *testing.T) {
//	    ctx := context.Background()
//	    log := logrus.New()
//	    log.SetLevel(logrus.DebugLevel)
//	    le := logrus.NewEntry(log)
//
//	    success, errorMsg, err := RunTypeScriptTest(ctx, le, "my-test", "my-test.ts")
//	    if err != nil {
//	        t.Fatal(err)
//	    }
//	    if !success {
//	        t.Fatalf("test failed: %s", errorMsg)
//	    }
//	}
func RunTypeScriptTest(
	ctx context.Context,
	le *logrus.Entry,
	pluginID string,
	tsFilePath string,
) (success bool, errorMsg string, err error) {
	// Set up a testbed with a QuickJS plugin host
	tb, err := SetupTestbedWithQuickJS(ctx, le)
	if err != nil {
		return false, "", err
	}
	defer tb.Release()

	// Determine paths
	// tsFilePath is relative to the test directory (e.g. "my-test.ts")
	// templatePath is in the same directory as this file
	templatePath := filepath.Join(filepath.Dir(tsFilePath), "testbed-wrapper.ts.tmpl")

	// Read the wrapper template
	templateBytes, err := os.ReadFile(templatePath)
	if err != nil {
		return false, "", fmt.Errorf("failed to read wrapper template: %w", err)
	}

	// Replace the placeholder with the test file name without extension.
	testFileName := strings.TrimSuffix(filepath.Base(tsFilePath), ".ts")
	wrapperContents := strings.ReplaceAll(string(templateBytes), "{{TEST_FILE_NAME}}", testFileName)

	// Keep relative imports beside the test without overwriting a tracked fixture.
	wrapper, err := os.CreateTemp(filepath.Dir(tsFilePath), "testbed-wrapper-*.ts")
	if err != nil {
		return false, "", errors.Wrap(err, "create wrapper file")
	}
	wrapperPath := wrapper.Name()
	defer os.Remove(wrapperPath)

	// Write and close the temporary TypeScript wrapper.
	_, writeErr := wrapper.WriteString(wrapperContents)
	closeErr := wrapper.Close()
	if writeErr != nil {
		return false, "", errors.Wrap(writeErr, "write wrapper file")
	}
	if closeErr != nil {
		return false, "", errors.Wrap(closeErr, "close wrapper file")
	}

	// Determine the repo root for resolving vendor paths.
	// The test CWD is typically the package directory
	// (e.g. sdk/world/types/).
	// Walk up until the search finds vendor/ or go.mod.
	repoRoot, err := reporoot.Find()
	if err != nil {
		return false, "", fmt.Errorf("failed to find repo root: %w", err)
	}
	vendorDir := filepath.Join(repoRoot, "vendor")

	// Allocate disposable output storage for the TypeScript bundle.
	outputRoot, err := os.MkdirTemp("", "bldr-resource-test-")
	if err != nil {
		return false, "", errors.Wrap(err, "create TypeScript build directory")
	}
	defer os.RemoveAll(outputRoot)

	// Resolve the wrapper path for the bundler entrypoint.
	absoluteWrapperPath, err := filepath.Abs(wrapperPath)
	if err != nil {
		return false, "", errors.Wrap(err, "resolve wrapper path")
	}

	// Bundle the TypeScript wrapper with the Spacewave SDK aliases.
	spacewaveVendor := filepath.Join(vendorDir, "github.com", "s4wave", "spacewave")
	result, err := bldr_web_bundler_rolldown.Build(
		ctx,
		le,
		outputRoot,
		repoRoot,
		&bldr_web_bundler_rolldown.BuildRequest{
			WorkingDir:     outputRoot,
			SourceRoot:     repoRoot,
			OutputRoot:     outputRoot,
			BldrDistRoot:   repoRoot,
			Entrypoints:    []*bldr_web_bundler_rolldown.Entrypoint{{Name: "test", InputPath: absoluteWrapperPath}},
			Format:         "es",
			Platform:       "browser",
			Target:         "es2022",
			EntryFileNames: "test.mjs",
			ChunkFileNames: "[name]-[hash].mjs",
			AssetFileNames: "[name]-[hash][extname]",
			Sourcemap:      "none",
			TreeShaking:    true,
			Aliases: map[string]string{
				"@aptre/bldr-sdk": filepath.Join(spacewaveVendor, "bldr", "sdk", "plugin.ts"),
			},
			PrefixAliases: map[string]string{
				"@go/":             vendorDir,
				"@aptre/bldr-sdk/": filepath.Join(spacewaveVendor, "bldr", "sdk"),
			},
		},
	)
	if err != nil {
		return false, "", errors.Wrap(err, "bundle TypeScript test")
	}

	// Require the expected TypeScript bundle entrypoint.
	outputPath := result.GetEntrypointOutputs()["test"]
	if outputPath != "test.mjs" {
		return false, "", errors.Errorf("TypeScript test output is %q", outputPath)
	}

	// Read the bundled script for the QuickJS host.
	scriptBytes, err := os.ReadFile(filepath.Join(outputRoot, outputPath))
	if err != nil {
		return false, "", errors.Wrap(err, "read bundled TypeScript test")
	}
	scriptContents := string(scriptBytes)

	// Load the bundled script into QuickJS
	pluginRef, err := tb.LoadQuickJSPlugin(ctx, pluginID, scriptContents)
	if err != nil {
		return false, "", fmt.Errorf("failed to load QuickJS plugin: %w", err)
	}
	defer pluginRef.Release()

	// Report that the QuickJS plugin is ready to run the test.
	le.Info("plugin started, waiting for test to complete...")

	// Wait for the test to complete and get the result
	success, errorMsg, err = tb.WaitForTestResult(ctx)
	if err != nil {
		return false, "", fmt.Errorf("error waiting for test result: %w", err)
	}

	return success, errorMsg, nil
}
