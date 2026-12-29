//go:build !js && !tinygo

package space_exec

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	"github.com/s4wave/spacewave/bldr/manifest/builder/resultworld"
	manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	validate_check "github.com/s4wave/spacewave/bldr/project/validate/check"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// failRoundTripper fails the test if any HTTP request is attempted during an offline build.
type failRoundTripper struct {
	t *testing.T
}

// RoundTrip rejects every network request.
func (f failRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	f.t.Errorf("unexpected network request during two-file build: %s %s", req.Method, req.URL)
	return nil, errors.New("network disabled in test")
}

// writeSpaceFolderFiles writes raw files into a fresh Space UnixFS directory at sourceKey.
func writeSpaceFolderFiles(t *testing.T, ctx context.Context, tb *testbed.Testbed, sender peer.ID, sourceKey string, files map[string][]byte) *forge_value.WorldObjectSnapshot {
	// Initialize the directory object and write each file verbatim.
	t.Helper()
	if _, _, err := unixfs_world.FsInit(ctx, tb.WorldState, sender, sourceKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		obj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = unixfs_world.FsMknodWithContent(ctx, tb.WorldState, obj, sender, unixfs_world.FSType_FSType_FS_NODE,
			[]string{name}, unixfs.NewFSCursorNodeType_File(), int64(len(data)), bytes.NewReader(data), 0o644, time.Now())
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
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

// TestBuildSpaceAppTwoFiles verifies that a two-file Space app builds in process
// with no toolchain on PATH, zero network fetches, carried SDK revision provenance,
// no execution of module-level side effects, actionable refusal for unpinned bare
// imports, and support for pinned package.json + bun.lock additions.
func TestBuildSpaceAppTwoFiles(t *testing.T) {
	// Start an in-memory Space testbed with no external binaries on PATH.
	t.Setenv("PATH", t.TempDir())
	ctx := t.Context()
	handlers := NewDefaultRegistry()
	tb, sender := setupIntegrationTest(t, handlers)

	// Register the production handler with a failing HTTP client for offline tests.
	httpClient := &http.Client{Transport: failRoundTripper{t: t}}
	handlers.Register(BuildPluginConfigID, func(ctx context.Context, le *logrus.Entry, ws world.WorldState, handle forge_target.ExecControllerHandle, inputs forge_target.InputMap, data []byte) (Handler, error) {
		h, err := NewBuildPluginHandlerWithBus(ctx, tb.Bus, le, ws, handle, inputs, data)
		if err != nil {
			return nil, err
		}
		h.(*buildPluginHandler).httpClient = httpClient
		return h, nil
	})

	// 1. Build plugin/colors verbatim as a two-file folder with no import rewriting.
	appSrc, err := os.ReadFile(filepath.Join("../../../plugin/colors/app.ts"))
	if err != nil {
		t.Fatal(err)
	}
	viewSrc, err := os.ReadFile(filepath.Join("../../../plugin/colors/view.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	snap := writeSpaceFolderFiles(t, ctx, tb, sender, "apps/colors", map[string][]byte{
		"app.ts":   appSrc,
		"view.tsx": viewSrc,
	})
	config := []byte(`{"manifest_id":"colors","platform_id":"js","milli_cpu":1000,"memory_bytes":1073741824}`)
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "space-app-colors", BuildPluginConfigID, config,
		&forge_target.ValueSet{Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", snap)}})

	start := time.Now()
	execution := runTestExecution(t, tb, "space-app-colors", sender)
	assertComplete(t, execution)
	t.Logf("two-file colors build time: %v", time.Since(start))

	// Verify the built manifest contains the generated backend entrypoint and view module.
	output := findOutput(execution, "manifest").GetWorldObjectSnapshot().GetRootRef()
	assertBuildProvenance(t, ctx, tb, output, snap.GetRootRef())
	err = manifest_world.AccessManifest(ctx, tb.Logger, tb.WorldState.AccessWorldState, output,
		func(ctx context.Context, _ *bucket_lookup.Cursor, _ *block.Cursor, built *manifest.Manifest, dist, assets *unixfs.FSHandle) error {
			entry, err := fs.ReadFile(unixfs_iofs.NewFS(ctx, dist), built.GetEntrypoint())
			if err != nil {
				return err
			}
			backendMod, err := fs.ReadFile(unixfs_iofs.NewFS(ctx, assets), "modules/0.mjs")
			if err != nil {
				return err
			}

			// Find the view as the plugin host does: by its source path in the web
			// manifest.
			webManifest, err := fs.ReadFile(unixfs_iofs.NewFS(ctx, assets), bldr_plugin.PluginWebManifestPath)
			if err != nil {
				return err
			}
			viewFile := fastjson.GetString(webManifest, validate_check.SpaceAppViewEntryPath, "file")
			if viewFile == "" {
				return errors.Errorf("web manifest does not name the view: %s", webManifest)
			}
			viewMod, err := fs.ReadFile(unixfs_iofs.NewFS(ctx, assets), bldr_plugin.PluginWebAssetsDir+viewFile)
			if err != nil {
				return err
			}

			// Check that the entrypoint starts the backend, and that neither leaves
			// an import that QuickJS cannot resolve.
			entryText := string(entry)
			if !strings.Contains(entryText, "/assets/modules/0.mjs") {
				return errors.New("dist entrypoint missing backend module path")
			}
			if strings.Contains(entryText, `from "@aptre/`) || strings.Contains(entryText, `from"@aptre/`) {
				return errors.New("dist entrypoint left @aptre/ import external for QuickJS")
			}
			if strings.Contains(string(backendMod), `from "@aptre/`) || strings.Contains(string(backendMod), `from"@aptre/`) {
				return errors.New("backend module left @aptre/ import external for QuickJS")
			}
			// Check that colors/votes is compiled into the assets (either inline or shared chunk).
			assetsFS := unixfs_iofs.NewFS(ctx, assets)
			foundAppID := strings.Contains(string(backendMod), "colors/votes")
			if !foundAppID {
				_ = fs.WalkDir(assetsFS, ".", func(p string, d fs.DirEntry, err error) error {
					if err != nil || d.IsDir() || !strings.HasSuffix(p, ".mjs") {
						return nil
					}
					if b, readErr := fs.ReadFile(assetsFS, p); readErr == nil && strings.Contains(string(b), "colors/votes") {
						foundAppID = true
					}
					return nil
				})
			}
			if !foundAppID {
				return errors.New("compiled assets missing app id colors/votes")
			}
			// Check that the view imports the kit and the view API by the names that
			// the page's import map binds.
			for _, want := range []string{`"bldr-web-pkg/@s4wave/web/app-view/index.mjs"`, `"bldr-web-pkg/@s4wave/web/app-view/kit.mjs"`} {
				if !strings.Contains(string(viewMod), want) {
					return errors.Errorf("view module does not import %s", want)
				}
			}
			if !strings.Contains(string(viewMod), "@scope ([data-sw-app-") || !strings.Contains(string(viewMod), "size-5") {
				return errors.New("view module missing build-compiled scoped utility CSS")
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}

	// Verify the build result InputManifest records carried/sdk-revision.
	result, _, err := resultworld.LookupManifestBuildResult(ctx, tb.WorldState, manifest.NewManifestArtifactKey(output))
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(result.GetInputManifest().GetFiles()))
	for _, f := range result.GetInputManifest().GetFiles() {
		paths = append(paths, f.GetPath())
	}
	for _, want := range []string{"carried/sdk-revision", "stylecompile/compiler-version", "stylecompile/theme-digest"} {
		if !slices.Contains(paths, want) {
			t.Fatalf("build provenance omitted %q: %v", want, paths)
		}
	}

	// 2. Verify an app.ts with a module-level side effect builds without executing it.
	sideEffectSrc := append([]byte("throw new Error('must not run during build');\n"), appSrc...)
	snapSide := writeSpaceFolderFiles(t, ctx, tb, sender, "apps/side-effect", map[string][]byte{
		"app.ts":   sideEffectSrc,
		"view.tsx": viewSrc,
	})
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "space-app-side-effect", BuildPluginConfigID, config,
		&forge_target.ValueSet{Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", snapSide)}})
	execSide := runTestExecution(t, tb, "space-app-side-effect", sender)
	assertComplete(t, execSide)

	// 3. Verify an unpinned bare import is refused with package name and files to add, with zero fetches.
	unpinnedSrc := append([]byte("import leftPad from 'left-pad'\nvoid leftPad\n"), appSrc...)
	snapUnpinned := writeSpaceFolderFiles(t, ctx, tb, sender, "apps/unpinned", map[string][]byte{
		"app.ts":   unpinnedSrc,
		"view.tsx": viewSrc,
	})
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "space-app-unpinned", BuildPluginConfigID, config,
		&forge_target.ValueSet{Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", snapUnpinned)}})
	execUnpinned := runTestExecution(t, tb, "space-app-unpinned", sender)
	if execUnpinned.GetResult().IsSuccessful() {
		t.Fatal("expected unpinned import build to fail, but it succeeded")
	}
	errMsg := execUnpinned.GetResult().GetFailError()
	if !strings.Contains(errMsg, "left-pad") || !strings.Contains(errMsg, "package.json") || !strings.Contains(errMsg, "bun.lock") {
		t.Fatalf("unpinned error %q must name package and package.json + bun.lock", errMsg)
	}

	// 4. Verify a two-file folder adding package.json and bun.lock builds with its pinned package.
	tarball := repositoryTarball(t)
	sum := sha512.Sum512(tarball)
	integrity := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(tarball)
	}))
	defer server.Close()
	httpClient = server.Client()
	pinnedApp := append([]byte("import { answer } from 'answer'\nexport const checkAnswer = answer\n"), appSrc...)
	lock := `{"lockfileVersion":1,"workspaces":{"":{"dependencies":{"answer":"1.0.0"}}},"packages":{"answer":["answer@1.0.0",` + strconv.Quote(server.URL+"/answer-1.0.0.tgz") + `,{},` + strconv.Quote(integrity) + `]}}`
	snapPinned := writeSpaceFolderFiles(t, ctx, tb, sender, "apps/pinned", map[string][]byte{
		"app.ts":       pinnedApp,
		"view.tsx":     viewSrc,
		"package.json": []byte(`{"name":"pinned-colors","dependencies":{"answer":"1.0.0"}}`),
		"bun.lock":     []byte(lock),
	})
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "space-app-pinned", BuildPluginConfigID, config,
		&forge_target.ValueSet{Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", snapPinned)}})
	execPinned := runTestExecution(t, tb, "space-app-pinned", sender)
	assertComplete(t, execPinned)
}
