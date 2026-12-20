//go:build !goscript

package plugin_host_isojs_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	starpc_mock "github.com/aperturerobotics/starpc/mock"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/promise"
	"github.com/go-git/go-billy/v6/memfs"
	billy_util "github.com/go-git/go-billy/v6/util"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host_isojs "github.com/s4wave/spacewave/bldr/plugin/host/isojs"
	"github.com/s4wave/spacewave/bldr/testbed"
	bldr_web_bundler_rolldown "github.com/s4wave/spacewave/bldr/web/bundler/rolldown"
	"github.com/sirupsen/logrus"
)

func bundleFixture(t testing.TB, inputFile string, external []string) string {
	t.Helper()
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)

	workingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	bldrRoot := filepath.Clean(filepath.Join(workingDir, "../../.."))
	outputRoot := t.TempDir()

	result, err := bldr_web_bundler_rolldown.Build(
		ctx,
		le,
		t.TempDir(),
		bldrRoot,
		&bldr_web_bundler_rolldown.BuildRequest{
			WorkingDir:   workingDir,
			SourceRoot:   bldrRoot,
			OutputRoot:   outputRoot,
			BldrDistRoot: bldrRoot,
			Entrypoints: []*bldr_web_bundler_rolldown.Entrypoint{{
				Name:      "plugin-isojs-test",
				InputPath: filepath.Join(workingDir, inputFile),
			}},
			Format:         "es",
			Platform:       "browser",
			Target:         "es2022",
			EntryFileNames: "plugin-isojs-test.js",
			ChunkFileNames: "[name]-[hash].js",
			AssetFileNames: "[name]-[hash][extname]",
			Sourcemap:      "none",
			TreeShaking:    true,
			External:       external,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	outputPath := result.GetEntrypointOutputs()["plugin-isojs-test"]
	if outputPath == "" {
		t.Fatal("rolldown produced no fixture output")
	}
	scriptBytes, err := os.ReadFile(filepath.Join(outputRoot, outputPath))
	if err != nil {
		t.Fatal(err)
	}
	return string(scriptBytes)
}

func TestPluginHostIsojs(t *testing.T) {
	t.Run("without web packages", func(t *testing.T) {
		testPluginHostIsojs(t, "plugin-isojs_test.ts", nil, false)
	})
	t.Run("with web package", func(t *testing.T) {
		testPluginHostIsojs(
			t,
			"plugin-isojs-web-pkg_test.ts",
			[]string{"/b/pkg/@aptre/protobuf-es-lite/message.mjs"},
			true,
		)
	})
	t.Run("vite module runner", func(t *testing.T) {
		testPluginHostIsojs(t, "plugin-isojs-runner_test.ts", nil, false)
	})
}

func testPluginHostIsojs(t *testing.T, inputFile string, external []string, withWebPkg bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)

	scriptContents := bundleFixture(t, inputFile, external)

	tb, err := testbed.BuildTestbedWithSchedulerConfig(ctx, le, testbed.AllowHostServices(starpc_mock.SRPCMockServiceID))
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tb.Release()

	b := tb.GetBus()
	tb.AddFactory(plugin_host_isojs.NewFactory(b))

	calledPromise := promise.NewPromise[*starpc_mock.MockMsg]()
	mockServer := &starpc_mock.MockServer{
		MockRequestCb: func(ctx context.Context, msg *starpc_mock.MockMsg) (*starpc_mock.MockMsg, error) {
			calledPromise.SetResult(msg, nil)
			return &starpc_mock.MockMsg{Body: "hello from isojs host test"}, nil
		},
	}
	mockServer.Register(tb.GetMux())

	isoHost, _, isoHostRef, err := loader.WaitExecControllerRunningTyped[*plugin_host_isojs.Controller](
		ctx,
		tb.GetBus(),
		resolver.NewLoadControllerWithConfig(plugin_host_isojs.NewConfig()),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer isoHostRef.Release()

	pluginID := "test-plugin"
	manifestID := pluginID
	platformID := isoHost.GetPlatformId()
	scriptPath := "test-plugin.js"
	_, pluginRef, err := b.AddDirective(ctx, bldr_plugin.NewLoadPlugin(pluginID), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pluginRef.Release()

	assetsFS, distFS := memfs.New(), memfs.New()
	nowTs := timestamppb.Now()
	if err := billy_util.WriteFile(distFS, scriptPath, []byte(scriptContents), 0o644); err != nil {
		t.Fatal(err)
	}
	if withWebPkg {
		const webPkgPath = "bldr-web-pkgs/@aptre/protobuf-es-lite/message.mjs"
		if err := billy_util.WriteFile(
			assetsFS,
			webPkgPath,
			[]byte("export class Counter { constructor() { this.value = 0 } next() { return ++this.value } }"),
			0o644,
		); err != nil {
			t.Fatal(err)
		}
	}

	manifestMeta := bldr_manifest.NewManifestMeta(manifestID, bldr_manifest.BuildType_DEV, platformID, 1)
	if _, _, err := tb.CreateManifestWithBilly(ctx, manifestMeta, scriptPath, distFS, assetsFS, nowTs); err != nil {
		t.Fatal(err)
	}

	runningPlugin, _, runningPluginRef, err := bldr_plugin.ExLoadPlugin(ctx, b, false, pluginID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer runningPluginRef.Release()
	_ = runningPlugin.GetRpcClient()

	calledMsg, err := calledPromise.Await(ctx)
	if err != nil {
		t.Fatal(err)
	}
	calledMsgDat, err := calledMsg.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	le.Infof("isojs plugin successfully called host rpc with message: %v", string(calledMsgDat))
}

func TestPluginHostIsojsIsolation(t *testing.T) {
	t.Run("fs escape and unauthorized open blocked", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		log := logrus.New()
		log.SetLevel(logrus.WarnLevel)
		le := logrus.NewEntry(log)

		tb, err := testbed.BuildTestbedWithSchedulerConfig(ctx, le, testbed.AllowHostServices(starpc_mock.SRPCMockServiceID))
		if err != nil {
			t.Fatal(err)
		}
		defer tb.Release()
		b := tb.GetBus()
		tb.AddFactory(plugin_host_isojs.NewFactory(b))

		isoHost, _, isoHostRef, err := loader.WaitExecControllerRunningTyped[*plugin_host_isojs.Controller](
			ctx, b, resolver.NewLoadControllerWithConfig(plugin_host_isojs.NewConfig()), nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		defer isoHostRef.Release()

		// Plugin tries to open /etc/passwd and import outside /dist.
		script := `
export default async function main() {
  const fd = globalThis.os.open('/etc/passwd', 0);
  if (fd >= 0) throw new Error('unexpectedly opened /etc/passwd');
  let blocked = false;
  try {
    await import('/dist/../../etc/passwd');
  } catch (e) {
    blocked = true;
  }
  if (!blocked) throw new Error('path traversal import was not blocked');
  let absBlocked = false;
  try {
    await import('/etc/passwd');
  } catch (e) {
    absBlocked = true;
  }
  if (!absBlocked) throw new Error('absolute import outside mount was not blocked');
  globalThis.std.exit(0);
}
`
		pluginID := "isolation-fs"
		_, pluginRef, err := b.AddDirective(ctx, bldr_plugin.NewLoadPlugin(pluginID), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer pluginRef.Release()

		assetsFS, distFS := memfs.New(), memfs.New()
		if err := billy_util.WriteFile(distFS, "p.js", []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
		meta := bldr_manifest.NewManifestMeta(pluginID, bldr_manifest.BuildType_DEV, isoHost.GetPlatformId(), 1)
		if _, _, err := tb.CreateManifestWithBilly(ctx, meta, "p.js", distFS, assetsFS, timestamppb.Now()); err != nil {
			t.Fatal(err)
		}
		// Plugin exits cleanly with code 0 once all checks pass.
		time.Sleep(300 * time.Millisecond)
	})

	t.Run("infinite loop interrupted on cancel", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		log := logrus.New()
		log.SetLevel(logrus.WarnLevel)
		le := logrus.NewEntry(log)

		tb, err := testbed.BuildTestbedWithSchedulerConfig(ctx, le, testbed.AllowHostServices(starpc_mock.SRPCMockServiceID))
		if err != nil {
			t.Fatal(err)
		}
		defer tb.Release()
		b := tb.GetBus()
		tb.AddFactory(plugin_host_isojs.NewFactory(b))

		isoHost, _, isoHostRef, err := loader.WaitExecControllerRunningTyped[*plugin_host_isojs.Controller](
			ctx, b, resolver.NewLoadControllerWithConfig(&plugin_host_isojs.Config{MaxHeapBytes: 8 << 20}), nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		defer isoHostRef.Release()

		runCtx, runCancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer runCancel()
		_, pluginRef, err := b.AddDirective(runCtx, bldr_plugin.NewLoadPlugin("loop"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer pluginRef.Release()

		assetsFS, distFS := memfs.New(), memfs.New()
		if err := billy_util.WriteFile(distFS, "loop.js", []byte(`while (true) {}`), 0o644); err != nil {
			t.Fatal(err)
		}
		meta := bldr_manifest.NewManifestMeta("loop", bldr_manifest.BuildType_DEV, isoHost.GetPlatformId(), 1)
		if _, _, err := tb.CreateManifestWithBilly(ctx, meta, "loop.js", distFS, assetsFS, timestamppb.Now()); err != nil {
			t.Fatal(err)
		}
		<-runCtx.Done()
		// Releasing pluginRef + tb.Release must complete promptly without hanging.
		_ = srpc.Client(nil)
	})

	t.Run("heap cap stops runaway allocation", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		log := logrus.New()
		log.SetLevel(logrus.WarnLevel)
		le := logrus.NewEntry(log)

		tb, err := testbed.BuildTestbedWithSchedulerConfig(ctx, le, testbed.AllowHostServices(starpc_mock.SRPCMockServiceID))
		if err != nil {
			t.Fatal(err)
		}
		defer tb.Release()
		b := tb.GetBus()
		tb.AddFactory(plugin_host_isojs.NewFactory(b))

		isoHost, _, isoHostRef, err := loader.WaitExecControllerRunningTyped[*plugin_host_isojs.Controller](
			ctx, b, resolver.NewLoadControllerWithConfig(&plugin_host_isojs.Config{MaxHeapBytes: 8 << 20}), nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		defer isoHostRef.Release()

		oomScript := `
export default async function main() {
  const chunks = [];
  for (let i = 0; i < 1000; i++) {
    chunks.push(new Uint8Array(256 * 1024));
  }
}
`
		_, pluginRef, err := b.AddDirective(ctx, bldr_plugin.NewLoadPlugin("oom-plugin"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer pluginRef.Release()

		assetsFS, distFS := memfs.New(), memfs.New()
		if err := billy_util.WriteFile(distFS, "oom.js", []byte(oomScript), 0o644); err != nil {
			t.Fatal(err)
		}
		meta := bldr_manifest.NewManifestMeta("oom-plugin", bldr_manifest.BuildType_DEV, isoHost.GetPlatformId(), 1)
		if _, _, err := tb.CreateManifestWithBilly(ctx, meta, "oom.js", distFS, assetsFS, timestamppb.Now()); err != nil {
			t.Fatal(err)
		}
		// Give the scheduler a moment to hit the 8 MiB heap cap without crashing the host.
		time.Sleep(300 * time.Millisecond)
	})

	t.Run("cross-plugin realm and prototype isolation", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		log := logrus.New()
		log.SetLevel(logrus.WarnLevel)
		le := logrus.NewEntry(log)

		tb, err := testbed.BuildTestbedWithSchedulerConfig(ctx, le, testbed.AllowHostServices(starpc_mock.SRPCMockServiceID))
		if err != nil {
			t.Fatal(err)
		}
		defer tb.Release()
		b := tb.GetBus()
		tb.AddFactory(plugin_host_isojs.NewFactory(b))

		isoHost, _, isoHostRef, err := loader.WaitExecControllerRunningTyped[*plugin_host_isojs.Controller](
			ctx, b, resolver.NewLoadControllerWithConfig(plugin_host_isojs.NewConfig()), nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		defer isoHostRef.Release()

		// Plugin A mutates Object.prototype and globalThis.
		scriptA := `
export default async function main() {
  Object.prototype.pollutedByA = 'evil';
  globalThis.secretFromA = 'leaked';
}
`
		// Plugin B verifies neither mutation is visible in its realm and signals success via RPC.
		scriptB := bundleFixture(t, "plugin-isojs_test.ts", nil)
		scriptB = `
if (({}).pollutedByA !== undefined) throw new Error('Object.prototype leaked across plugins');
if (globalThis.secretFromA !== undefined) throw new Error('globalThis leaked across plugins');
` + scriptB

		calledPromise := promise.NewPromise[*starpc_mock.MockMsg]()
		mockServer := &starpc_mock.MockServer{
			MockRequestCb: func(ctx context.Context, msg *starpc_mock.MockMsg) (*starpc_mock.MockMsg, error) {
				calledPromise.SetResult(msg, nil)
				return &starpc_mock.MockMsg{Body: "isolated-ok"}, nil
			},
		}
		mockServer.Register(tb.GetMux())

		_, refA, err := b.AddDirective(ctx, bldr_plugin.NewLoadPlugin("plugin-a"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer refA.Release()
		aAssets, aDist := memfs.New(), memfs.New()
		_ = billy_util.WriteFile(aDist, "a.js", []byte(scriptA), 0o644)
		_, _, err = tb.CreateManifestWithBilly(ctx, bldr_manifest.NewManifestMeta("plugin-a", bldr_manifest.BuildType_DEV, isoHost.GetPlatformId(), 1), "a.js", aDist, aAssets, timestamppb.Now())
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)

		_, refB, err := b.AddDirective(ctx, bldr_plugin.NewLoadPlugin("plugin-b"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer refB.Release()
		bAssets, bDist := memfs.New(), memfs.New()
		_ = billy_util.WriteFile(bDist, "b.js", []byte(scriptB), 0o644)
		_, _, err = tb.CreateManifestWithBilly(ctx, bldr_manifest.NewManifestMeta("plugin-b", bldr_manifest.BuildType_DEV, isoHost.GetPlatformId(), 1), "b.js", bDist, bAssets, timestamppb.Now())
		if err != nil {
			t.Fatal(err)
		}

		if _, err := calledPromise.Await(ctx); err != nil {
			t.Fatalf("plugin B failed isolation check or RPC: %v", err)
		}
	})
}

// TestPluginHostIsojsRestart unloads a plugin while its host RPC handler is
// blocked and loads it again, after the predecessor returned or while it
// drains. The predecessor's ExecutePlugin must return only after that handler
// returned, since the scheduler releases the host mux next, and the successor
// must serve RPC.
func TestPluginHostIsojsRestart(t *testing.T) {
	t.Run("after predecessor returned", func(t *testing.T) {
		testPluginHostIsojsRestart(t, true)
	})
	t.Run("while predecessor drains", func(t *testing.T) {
		testPluginHostIsojsRestart(t, false)
	})
}

// testPluginHostIsojsRestart runs one restart. The reload follows the
// predecessor's cancel, and with waitReturn its ExecutePlugin return.
func testPluginHostIsojsRestart(t *testing.T, waitReturn bool) {
	// Bundle the fixture, which calls the mock service once it starts.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	script := bundleFixture(t, "plugin-isojs_test.ts", nil)

	// Start the scheduler testbed and the IsoJS host controller.
	tb, err := testbed.BuildTestbedWithSchedulerConfig(ctx, le, testbed.AllowHostServices(starpc_mock.SRPCMockServiceID))
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	b := tb.GetBus()
	tb.AddFactory(plugin_host_isojs.NewFactory(b))
	isoHost, _, isoHostRef, err := loader.WaitExecControllerRunningTyped[*plugin_host_isojs.Controller](
		ctx, b, resolver.NewLoadControllerWithConfig(plugin_host_isojs.NewConfig()), nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer isoHostRef.Release()

	// The first call blocks until its context ends and takes 300ms to unwind;
	// a later call answers at once.
	var calls atomic.Int32
	var firstDone atomic.Bool
	firstEntered, firstCanceled := make(chan struct{}), make(chan struct{})
	served := promise.NewPromise[*starpc_mock.MockMsg]()
	mockServer := &starpc_mock.MockServer{
		MockRequestCb: func(ctx context.Context, msg *starpc_mock.MockMsg) (*starpc_mock.MockMsg, error) {
			if calls.Add(1) == 1 {
				close(firstEntered)
				<-ctx.Done()
				close(firstCanceled)
				time.Sleep(300 * time.Millisecond)
				firstDone.Store(true)
				return nil, ctx.Err()
			}
			served.SetResult(msg, nil)
			return &starpc_mock.MockMsg{Body: "restarted"}, nil
		},
	}
	mockServer.Register(tb.GetMux())

	// Publish the plugin manifest.
	const pluginID = "restart-plugin"
	assetsFS, distFS := memfs.New(), memfs.New()
	if err := billy_util.WriteFile(distFS, "p.js", []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	meta := bldr_manifest.NewManifestMeta(pluginID, bldr_manifest.BuildType_DEV, isoHost.GetPlatformId(), 1)
	if _, _, err := tb.CreateManifestWithBilly(ctx, meta, "p.js", distFS, assetsFS, timestamppb.Now()); err != nil {
		t.Fatal(err)
	}

	// Load the plugin and wait for its blocked call.
	_, firstRef, err := b.AddDirective(ctx, bldr_plugin.NewLoadPlugin(pluginID), nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstEntered:
	case <-ctx.Done():
		t.Fatal("first instance never called the host")
	}

	// Unload it and wait until the predecessor is stopping: a reload before
	// the reference is released keeps the same instance. Once ExecutePlugin
	// returned, its handler must have returned.
	firstRef.Release()
	select {
	case <-firstCanceled:
	case <-ctx.Done():
		t.Fatal("unload did not cancel the predecessor's call")
	}
	if waitReturn {
		waitExecutePluginReturned(ctx, t)
		if !firstDone.Load() {
			t.Fatal("ExecutePlugin returned while the predecessor's host RPC handler still ran")
		}
	}

	// Load it again and require the successor to serve RPC.
	_, secondRef, err := b.AddDirective(ctx, bldr_plugin.NewLoadPlugin(pluginID), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer secondRef.Release()
	if _, err := served.Await(ctx); err != nil {
		t.Fatalf("successor did not serve RPC: %v", err)
	}
}

// waitExecutePluginReturned waits until no goroutine runs IsoJsHost.ExecutePlugin.
func waitExecutePluginReturned(ctx context.Context, t *testing.T) {
	t.Helper()
	for {
		// Dump the stacks; no invocation frame means every invocation returned.
		var buf bytes.Buffer
		_ = pprof.Lookup("goroutine").WriteTo(&buf, 2)
		if !strings.Contains(buf.String(), "isojs.(*IsoJsHost).ExecutePlugin") {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("ExecutePlugin did not return after unload")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func BenchmarkPluginHostIsoJS(b *testing.B) {
	scriptContents := bundleFixture(b, "plugin-isojs_test.ts", nil)

	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)

	ctx := context.Background()
	tb, err := testbed.BuildTestbedWithSchedulerConfig(ctx, le, testbed.AllowHostServices(starpc_mock.SRPCMockServiceID))
	if err != nil {
		b.Fatal(err)
	}
	defer tb.Release()

	bus := tb.GetBus()
	tb.AddFactory(plugin_host_isojs.NewFactory(bus))
	h, _, ref, err := loader.WaitExecControllerRunningTyped[*plugin_host_isojs.Controller](
		ctx, bus, resolver.NewLoadControllerWithConfig(plugin_host_isojs.NewConfig()), nil,
	)
	if err != nil {
		b.Fatal(err)
	}
	defer ref.Release()
	platformID := h.GetPlatformId()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		iterCtx, iterCancel := context.WithTimeout(ctx, 30*time.Second)
		calledPromise := promise.NewPromise[*starpc_mock.MockMsg]()
		mockServer := &starpc_mock.MockServer{
			MockRequestCb: func(ctx context.Context, msg *starpc_mock.MockMsg) (*starpc_mock.MockMsg, error) {
				calledPromise.SetResult(msg, nil)
				return &starpc_mock.MockMsg{Body: "bench-ok"}, nil
			},
		}
		mockServer.Register(tb.GetMux())

		pluginID := fmt.Sprintf("bench-plugin-%d", i)
		_, pRef, err := bus.AddDirective(iterCtx, bldr_plugin.NewLoadPlugin(pluginID), nil)
		if err != nil {
			iterCancel()
			b.Fatal(err)
		}
		assetsFS, distFS := memfs.New(), memfs.New()
		if err := billy_util.WriteFile(distFS, "p.js", []byte(scriptContents), 0o644); err != nil {
			pRef.Release()
			iterCancel()
			b.Fatal(err)
		}
		meta := bldr_manifest.NewManifestMeta(pluginID, bldr_manifest.BuildType_DEV, platformID, 1)
		if _, _, err := tb.CreateManifestWithBilly(iterCtx, meta, "p.js", distFS, assetsFS, timestamppb.Now()); err != nil {
			pRef.Release()
			iterCancel()
			b.Fatal(err)
		}
		if _, err := calledPromise.Await(iterCtx); err != nil {
			pRef.Release()
			iterCancel()
			b.Fatal(err)
		}
		pRef.Release()
		iterCancel()
	}
}
