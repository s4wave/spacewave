//go:build !js && !tinygo

package space_exec

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	"github.com/s4wave/spacewave/bldr/manifest/builder/resultworld"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/testbed"
	uuid "github.com/satori/go.uuid"
)

// spaceColorsConfig is the Bldr project of the colors plugin built from a Space.
const spaceColorsConfig = `{
  "id": "space-colors",
  "remotes": {"space": {"engineId": "wrong-world", "objectKey": "wrong-store"}},
  "manifests": {
    "space-colors": {
      "builder": {
        "id": "bldr/plugin/compiler/js",
        "config": {
          "webPkgs": [
            {"id": "@s4wave/web", "exclude": true},
            {"id": "@s4wave/ui", "exclude": true},
            {"id": "spacewave/view", "exclude": true}
          ],
          "viteConfigPaths": ["vite.config.ts"],
          "viteDisableProjectConfig": true,
          "modules": [
            {"kind": "JS_MODULE_KIND_BACKEND", "path": "./backend.ts", "entrypoint": true},
            {"kind": "JS_MODULE_KIND_FRONTEND", "path": "./view.tsx"}
          ]
        }
      }
    }
  }
}`

// writeSpaceColorsFiles writes the colors app and viewer, rewritten to import
// the shipped SDK closure, into the Space directory at sourceKey.
func writeSpaceColorsFiles(t *testing.T, ctx context.Context, tb *testbed.Testbed, sender peer.ID, sourceKey string) {
	// Read the actual plugin sources and point their SDK imports at the closure.
	t.Helper()
	files := map[string]string{
		"package.json":   `{"type":"module","dependencies":{"zod":"4.3.6"},"devDependencies":{"@vitejs/plugin-react":"6.0.5","vite":"8.2.2"}}`,
		"vite.config.ts": "import react from '@vitejs/plugin-react'\nexport default { plugins: [react()] }\n",
	}
	// Write a minimal backend entry alongside the colors app and view for the native bldr.yaml test.
	files["backend.ts"] = "import { defineAppPlugin } from '@go/github.com/s4wave/spacewave/sdk/app/plugin.js'\nimport app from './app.js'\nexport default defineAppPlugin(app, './view.tsx')\n"
	for _, name := range []string{"app.ts", "view.tsx"} {
		data, err := os.ReadFile(filepath.Join("../../../plugin/colors", name))
		if err != nil {
			t.Fatal(err)
		}
		source := strings.ReplaceAll(string(data), "'spacewave/app'", "'@go/github.com/s4wave/spacewave/sdk/app/index.js'")
		files[name] = source
	}

	// Write each file into the Space directory.
	for name, source := range files {
		obj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = unixfs_world.FsMknodWithContent(ctx, tb.WorldState, obj, sender, unixfs_world.FSType_FSType_FS_NODE,
			[]string{name}, unixfs.NewFSCursorNodeType_File(), int64(len(source)), bytes.NewBufferString(source), 0o644, time.Now())
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
}

// assertBuildProvenance checks the build result retains the exact source root
// in its local bucket and exposes it to garbage collection.
func assertBuildProvenance(t *testing.T, ctx context.Context, tb *testbed.Testbed, output *bucket.ObjectRef, root *bucket.ObjectRef) {
	// Look up the result stored beside the artifact, reporting failures to the caller.
	t.Helper()
	provenance, _, err := resultworld.LookupManifestBuildResult(ctx, tb.WorldState, manifest.NewManifestArtifactKey(output))
	if err != nil {
		t.Fatal(err)
	}
	if provenance.GetSourceRef().GetBucketId() != "" || !provenance.GetSourceRef().GetRootRef().EqualVT(root.GetRootRef()) {
		t.Fatal("build provenance did not retain the exact source in its local bucket")
	}

	// Check the source root is among the references the result retains.
	retained, err := block.ExtractBlockRefs(provenance)
	if err != nil {
		t.Fatal(err)
	}
	foundSource := false
	for _, ref := range retained {
		if ref.EqualVT(root.GetRootRef()) {
			foundSource = true
		}
	}
	if !foundSource {
		t.Fatal("build provenance did not expose the source root to garbage collection")
	}
}

// TestBuildPluginFailClosedWithoutSandboxRuntime verifies that a Worker without
// an active sandbox runtime refuses non-block immutable Go/JS builds and live
// frontend builds fail-closed with ErrSandboxRuntimeRequired, while block-only
// builds (buildRepository and buildSpaceApp) still succeed on that exact Worker.
func TestBuildPluginFailClosedWithoutSandboxRuntime(t *testing.T) {
	// Prepare a Worker with NewDefaultRegistryWithBus (no sandbox runtime).
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	handlers := NewDefaultRegistry()
	tb, sender := setupIntegrationTest(t, handlers)
	handlers.Register(BuildPluginConfigID, NewBuildPluginHandler(tb.Bus))
	emptyReg, err := forge_sandbox.NewRegistry(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Seed a non-block bldr.yaml project and pin its snapshot.
	const nonBlockKey = "projects/non-block"
	createTestFS(t, ctx, tb.WorldState, sender, nonBlockKey, "bldr.yaml", []byte(spaceColorsConfig))
	nonBlockSnap := snapshotSpaceObject(t, ctx, tb, nonBlockKey)

	// Verify direct handler execution fails closed with ErrSandboxRuntimeRequired
	// across nil sandbox config, empty config, and empty sandbox registry for
	// immutable JS, immutable native Go, and live frontend builds.
	inputs := forge_target.InputMap{
		"source": forge_target.NewInputValueInline(forge_value.NewValueWithWorldObjectSnapshot("source", nonBlockSnap)),
		"world":  forge_target.NewInputValueWorld(tb.EngineID, tb.Engine, tb.WorldState),
	}
	configs := map[string]*PluginBuildConfig{
		"immutable-js": {
			ManifestId:  "space-colors",
			PlatformId:  "js",
			MilliCpu:    1000,
			MemoryBytes: 512 << 20,
		},
		"immutable-native": {
			ManifestId:  "space-colors",
			PlatformId:  "desktop/linux/amd64",
			MilliCpu:    1000,
			MemoryBytes: 512 << 20,
		},
		"live-frontend": {
			ManifestId:          "space-colors",
			FrontendId:          uuid.NewV4().String(),
			FrontendPeerId:      sender.String(),
			FrontendRoutePrefix: frontend.ServiceRoutePrefix("test/" + frontend.SRPCFrontendServiceID),
		},
	}
	sandboxModes := map[string]*SandboxBuildConfig{
		"nil-sandbox":    nil,
		"empty-sandbox":  {},
		"empty-registry": {Registry: emptyReg},
	}
	if err := tb.WorldState.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		handle := &pluginExecHandleStub{cursor: cs}
		for modeName, sbx := range sandboxModes {
			for cfgName, cfg := range configs {
				data, err := cfg.MarshalJSON()
				if err != nil {
					return err
				}
				handler, err := NewBuildPluginHandlerWithSandbox(tb.Bus, sbx)(ctx, tb.Logger, tb.WorldState, handle, inputs, data)
				if err != nil {
					t.Fatalf("%s/%s: construct handler: %v", modeName, cfgName, err)
				}
				execErr := handler.Execute(ctx)
				if !errors.Is(execErr, ErrSandboxRuntimeRequired) {
					t.Fatalf("%s/%s: Execute error = %v, want ErrSandboxRuntimeRequired", modeName, cfgName, execErr)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Verify a full Forge execution of a non-block build on the no-sandbox Worker
	// fails closed and publishes no manifest output.
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "build-nonblock-nosbx", BuildPluginConfigID,
		[]byte(`{"manifest_id":"space-colors","platform_id":"js","milli_cpu":1000,"memory_bytes":536870912}`),
		&forge_target.ValueSet{
			Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", nonBlockSnap)},
		})
	failedExec := runTestExecution(t, tb, "build-nonblock-nosbx", sender)
	if failedExec.GetResult().GetSuccess() {
		t.Fatal("non-block plugin build unexpectedly succeeded without a sandbox runtime")
	}
	if !strings.Contains(failedExec.GetResult().GetFailError(), ErrSandboxRuntimeRequired.Error()) {
		t.Fatalf("non-block fail error = %q, want %q", failedExec.GetResult().GetFailError(), ErrSandboxRuntimeRequired.Error())
	}

	// Verify block-only buildSpaceApp still succeeds on that exact no-sandbox Worker.
	appFiles := make(map[string][]byte, 2)
	for _, name := range []string{"app.ts", "view.tsx"} {
		data, err := os.ReadFile(filepath.Join("../../../plugin/colors", name))
		if err != nil {
			t.Fatal(err)
		}
		appFiles[name] = data
	}
	appSnap := writeSpaceFolderFiles(t, ctx, tb, sender, "apps/no-sandbox-app", appFiles)
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "build-space-app-nosbx", BuildPluginConfigID,
		[]byte(`{"manifest_id":"no-sandbox-app","platform_id":"js","milli_cpu":1000,"memory_bytes":536870912}`),
		&forge_target.ValueSet{
			Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", appSnap)},
		})
	appExec := runTestExecution(t, tb, "build-space-app-nosbx", sender)
	assertComplete(t, appExec)
	assertBuildProvenance(t, ctx, tb, findOutput(appExec, "manifest").GetWorldObjectSnapshot().GetRootRef(), appSnap.GetRootRef())

	// Verify block-only buildRepository (plugin-repos/*) still succeeds on that exact no-sandbox Worker.
	const repoStar = `project(id="repo-nosbx")
manifest("repo-nosbx", builder="bldr/plugin/compiler/js", description="Block-only repo", rev=1,
    config={"modules": [js_module("JS_MODULE_KIND_BACKEND", "./backend.ts", entrypoint=True)]})
`
	repoSnap := writeSpaceFolderFiles(t, ctx, tb, sender, "plugin-repos/no-sandbox-repo/workdir", map[string][]byte{
		"bldr.star":  []byte(repoStar),
		"backend.ts": []byte(`export default async function plugin() {}`),
	})
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "build-repo-nosbx", BuildPluginConfigID,
		[]byte(`{"manifest_id":"repo-nosbx","config_path":"bldr.star","platform_id":"js","milli_cpu":1000,"memory_bytes":536870912}`),
		&forge_target.ValueSet{
			Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", repoSnap)},
		})
	repoExec := runTestExecution(t, tb, "build-repo-nosbx", sender)
	assertComplete(t, repoExec)
	assertBuildProvenance(t, ctx, tb, findOutput(repoExec, "manifest").GetWorldObjectSnapshot().GetRootRef(), repoSnap.GetRootRef())
}

// snapshotSpaceObject reads and pins the WorldObjectSnapshot for sourceKey.
func snapshotSpaceObject(t *testing.T, ctx context.Context, tb *testbed.Testbed, sourceKey string) *forge_value.WorldObjectSnapshot {
	// Look up the Space object and capture its immutable snapshot.
	t.Helper()
	obj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(obj)
	snap, err := forge_value.NewWorldObjectSnapshot(ctx, obj, tb.WorldState)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}
