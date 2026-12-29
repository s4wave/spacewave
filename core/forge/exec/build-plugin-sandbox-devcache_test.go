//go:build !js && !tinygo

package space_exec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/memfs"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	"github.com/s4wave/spacewave/bldr/util/npm"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_s4fsns "github.com/s4wave/spacewave/forge/sandbox/s4fsns"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_sandbox_devcache "github.com/s4wave/spacewave/sdk/sandbox/devcache"
	sandbox_reconciler "github.com/s4wave/spacewave/sdk/sandbox/reconciler"
	"github.com/sirupsen/logrus"
)

// snapshotDirTree returns a deterministic map of relative file paths to their
// SHA-256 hex digest (or symlink target) for detecting any host cache mutation.
func snapshotDirTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			out[rel] = "symlink:" + target
			return nil
		}
		if d.IsDir() {
			out[rel] = "dir"
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		out[rel] = "file:" + hex.EncodeToString(h.Sum(nil))
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotDirTree(%s): %v", root, err)
	}
	return out
}

// assertDirTreeUnchanged fails t if root changed compared to want.
func assertDirTreeUnchanged(t *testing.T, label, root string, want map[string]string) {
	t.Helper()
	got := snapshotDirTree(t, root)
	if !maps.Equal(got, want) {
		t.Fatalf("%s host devcache mutated: before=%d entries after=%d entries", label, len(want), len(got))
	}
}

// resolveToolchainOnlyBindings returns read-only toolchain bindings (GOROOT,
// bun, node) without binding any host GOMODCACHE or BLDR_SHARED_INSTALL_CACHE,
// so devcache CoW mounts supply all dependency caches.
func resolveToolchainOnlyBindings(t *testing.T) (map[string]string, map[string]string) {
	t.Helper()
	bindings, _, env := resolveToolBindings(t)
	delete(bindings, "/opt/gomodcache")
	delete(env, "GOMODCACHE")
	delete(env, "GOCACHE")
	delete(env, "BUN_INSTALL_CACHE_DIR")
	delete(env, "BLDR_SHARED_INSTALL_CACHE")
	return bindings, env
}

// TestBuildPluginSandboxSpecDevCacheAndMountResolver verifies that a plugin
// build with a MountResolver constructs a SandboxSpec with signed OsRelease
// root, read-only CoW MOUNT_KIND_CACHE volumes, offline env vars, and an
// in-memory carried SDK cursor accepted by s4fs-ns.
func TestBuildPluginSandboxSpecDevCacheAndMountResolver(t *testing.T) {
	// Create a Space with a plugin source object and a real sandbox MountResolver.
	ctx := t.Context()
	tb, sender := setupIntegrationTest(t, NewDefaultRegistry())
	const sourceKey = "projects/devcache-spec"
	createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(spaceColorsConfig))

	cacheRoot := t.TempDir()
	mounts := sandbox_reconciler.NewMountResolver(tb.Logger, tb.WorldState, sender)
	mounts.SetSpaceID("space-devcache-test")
	mounts.SetCacheRoot(cacheRoot)

	h := &buildPluginHandler{
		source:     &forge_value.WorldObjectSnapshot{Key: sourceKey},
		manifestID: "space-colors",
		platformID: "js",
		configPath: "bldr.yaml",
		config: &PluginBuildConfig{
			ManifestId:  "space-colors",
			PlatformId:  "js",
			MilliCpu:    1000,
			MemoryBytes: 512 << 20,
		},
		sandbox: &SandboxBuildConfig{
			MountResolver: mounts,
			Root: &forge_sandbox.SandboxRoot{
				Source: &forge_sandbox.SandboxRoot_OsRelease{
					OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: "os/dev"},
				},
			},
		},
	}

	// Build the spec with carried SDK and devcache mounts and resolve caches.
	spec, err := h.buildSandboxSpec(true, true, sourceKey)
	if err != nil {
		t.Fatalf("buildSandboxSpec: %v", err)
	}
	resolved, err := mounts.ResolveMounts(ctx, filterSpecForMountResolver(spec, false))
	if err != nil {
		t.Fatalf("MountResolver.ResolveMounts: %v", err)
	}
	defer resolved.Release()

	// Verify all four devcache directories resolved inside cacheRoot.
	for _, target := range []string{
		"/cache/go-build",
		"/cache/go-mod",
		"/cache/bun",
		"/cache/bldr-web-pkgs",
	} {
		dir := resolved.CacheDirs[target]
		if dir == "" || !strings.HasPrefix(dir, cacheRoot) {
			t.Fatalf("resolved cache dir for %s = %q, want under %q", target, dir, cacheRoot)
		}
	}

	// Open the in-memory carried SDK cursor (zero host disk writes) and validate
	// the complete StartRequest through s4fsns.BuildContainerSpec.
	sdkCursor, err := NewCarriedSDKCursor()
	if err != nil {
		t.Fatalf("NewCarriedSDKCursor: %v", err)
	}
	defer sdkCursor.Release()
	wsCursor := unixfs_billy.NewBillyFSCursor(memfs.New(), "")
	defer wsCursor.Release()
	outCursor := unixfs_billy.NewBillyFSCursor(memfs.New(), "")
	defer outCursor.Release()
	spec.Backend = &forge_sandbox.SandboxSpec_S4FsNs{
		S4FsNs: &forge_sandbox.S4FsNsBackendConfig{ReadOnlyRoot: true},
	}
	cspec, err := sandbox_s4fsns.BuildContainerSpec(&forge_sandbox.StartRequest{
		RuntimeID: "plugin-devcache-spec-check",
		Spec:      spec,
		MountCursors: map[string]unixfs.FSCursor{
			bldr_sandbox.DefaultWorkspaceDir: wsCursor,
			bldr_sandbox.DefaultOutDir:       outCursor,
			bldr_sandbox.DefaultSDKDir:       sdkCursor,
		},
		CacheDirs: resolved.CacheDirs,
	}, nil)
	if err != nil {
		t.Fatalf("s4fsns.BuildContainerSpec: %v", err)
	}
	cspec.ScratchDir = t.TempDir()
	if err := cspec.Validate(); err != nil {
		t.Fatalf("ContainerSpec.Validate: %v", err)
	}
	if cspec.Image != "os://os/dev" {
		t.Fatalf("cspec.Image = %q, want os://os/dev", cspec.Image)
	}

	// Confirm every cache mount is CopyOnWrite + NoSuidNoDev and offline env is set.
	cowCacheTargets := 0
	for _, m := range cspec.Mounts {
		if strings.HasPrefix(m.Target, "/cache/") {
			if !m.CopyOnWrite || m.ReadOnly || !m.NoSuidNoDev || m.Cursor != nil {
				t.Fatalf("cache mount %+v must be host CopyOnWrite + NoSuidNoDev", m)
			}
			cowCacheTargets++
		}
	}
	if cowCacheTargets != 4 {
		t.Fatalf("cowCacheTargets = %d, want 4", cowCacheTargets)
	}
	for _, wantKV := range []string{
		"GOCACHE=/cache/go-build",
		"GOMODCACHE=/cache/go-mod",
		"BUN_INSTALL_CACHE_DIR=/cache/bun",
		"BLDR_SHARED_INSTALL_CACHE=/cache/bldr-web-pkgs",
		"GOPROXY=off",
		"GOSUMDB=off",
		"BLDR_OFFLINE=1",
	} {
		if !slices.Contains(cspec.Env, wantKV) {
			t.Errorf("ContainerSpec.Env missing %q", wantKV)
		}
	}
}

// TestBuildPluginSandboxDevCacheGoColdWarmAndConcurrentCoW proves that cold
// and warm Go plugin builds succeed offline under NETWORK_MODE_NONE using
// read-only CoW devcache mounts, and that concurrent cache-poisoning writes
// inside the sandbox never mutate the underlying host devcache volumes.
func TestBuildPluginSandboxDevCacheGoColdWarmAndConcurrentCoW(t *testing.T) {
	// Require Linux bwrap and prepare the bldr binary and host devcache volumes.
	requireLinuxBwrap(t)
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	bldrBin := buildTestBldrBinary(t, t.TempDir())
	bindings, env := resolveToolchainOnlyBindings(t)
	bindings["/opt/spacewave"] = repoRoot

	goModOut, err := exec.CommandContext(ctx, "go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatalf("go env GOMODCACHE: %v", err)
	}
	hostGoMod := strings.TrimSpace(string(goModOut))
	if hostGoMod == "" {
		t.Skip("host GOMODCACHE unavailable")
	}

	// Create isolated host devcache directories: go-build starts cold (empty),
	// while go-mod points at a populated module cache copy or host cache.
	devCacheDir := t.TempDir()
	hostGoBuild := filepath.Join(devCacheDir, "go-build")
	hostBun := filepath.Join(devCacheDir, "bun")
	hostBldrPkgs := filepath.Join(devCacheDir, "bldr-web-pkgs")
	for _, d := range []string{hostGoBuild, hostBun, hostBldrPkgs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cacheDirs := map[string]string{
		"/cache/go-build":      hostGoBuild,
		"/cache/go-mod":        hostGoMod,
		"/cache/bun":           hostBun,
		"/cache/bldr-web-pkgs": hostBldrPkgs,
	}

	// Build a minimal Go plugin project referencing Spacewave at /opt/spacewave.
	rootGoMod, err := os.ReadFile(filepath.Join(repoRoot, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	rootGoSum, err := os.ReadFile(filepath.Join(repoRoot, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	pluginGoMod := rewriteGoModForSandbox(string(rootGoMod), "example.com/devcache-go-plugin", "/opt/spacewave")
	const goBldrConfig = `{
  "id": "devcache-go",
  "manifests": {
    "devcache-go": {
      "builder": {
        "id": "bldr/plugin/compiler/go",
        "config": {
          "goPkgs": ["./hello"],
          "disableRpcFetch": true
        }
      }
    }
  }
}`
	const helloGo = `package hello

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
)

// NewFactory registers a minimal plugin controller factory.
func NewFactory(_ bus.Bus) controller.Factory {
	return nil
}
`
	platformID := "desktop/" + runtime.GOOS + "/" + runtime.GOARCH
	runGoBuild := func(t *testing.T, execName string) *forge_value.WorldObjectSnapshot {
		t.Helper()
		rt := newNamespaceBuildRuntime(bldrBin, "", bindings)
		reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
			Runtime:        rt,
			BldrEntrypoint: "/opt/bldr/bldr",
			Env:            env,
			ResolveCacheDirs: func(context.Context, *forge_sandbox.SandboxSpec) (map[string]string, error) {
				return maps.Clone(cacheDirs), nil
			},
		})
		tb, sender := setupIntegrationTest(t, reg)
		const sourceKey = "projects/devcache-go"
		createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(goBldrConfig))
		writeSpaceFiles(t, ctx, tb, sender, sourceKey, map[string]string{
			"go.mod":         pluginGoMod,
			"go.sum":         string(rootGoSum),
			"hello/hello.go": helloGo,
		})
		sourceObj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
		if err != nil {
			t.Fatal(err)
		}
		source, err := forge_value.NewWorldObjectSnapshot(ctx, sourceObj, tb.WorldState)
		world.ReleaseObjectState(sourceObj)
		if err != nil {
			t.Fatal(err)
		}
		createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, execName, BuildPluginConfigID,
			[]byte(`{"manifest_id":"devcache-go","platform_id":"`+platformID+`","milli_cpu":1000,"memory_bytes":1073741824}`),
			&forge_target.ValueSet{
				Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
			})
		execution := runTestExecution(t, tb, execName, sender)
		if !execution.GetResult().IsSuccessful() {
			for _, entry := range execution.GetLogEntries() {
				t.Logf("[%s] %s: %s", execName, entry.GetLevel(), entry.GetMessage())
			}
		}
		assertComplete(t, execution)
		return findOutput(execution, "manifest").GetWorldObjectSnapshot()
	}

	// Phase A (Cold GOCACHE): build succeeds offline and leaves host go-build empty.
	coldOut := runGoBuild(t, "go-devcache-cold")
	if coldOut.GetRootRef().GetEmpty() {
		t.Fatal("cold Go build returned empty manifest ref")
	}
	if entries, err := os.ReadDir(hostGoBuild); err != nil || len(entries) != 0 {
		t.Fatalf("cold CoW Go build mutated host go-build: entries=%d err=%v", len(entries), err)
	}

	// Phase B (Warm GOCACHE + concurrent poisoning): seed hostGoBuild with a
	// sentinel and real Go cache entries, snapshot the host tree, then run a
	// clean Go build concurrently with an adversarial sandbox mutating /cache/*.
	if err := os.WriteFile(filepath.Join(hostGoBuild, "sentinel.txt"), []byte("host-go-build-intact\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	warmScratch := t.TempDir()
	if err := os.WriteFile(filepath.Join(warmScratch, "go.mod"), []byte("module example.com/warm\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(warmScratch, "warm.go"), []byte("package warm\nfunc Answer() int { return 42 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	warmCmd := exec.CommandContext(ctx, "go", "build", ".")
	warmCmd.Dir = warmScratch
	warmCmd.Env = append(os.Environ(), "GOCACHE="+hostGoBuild, "GOPROXY=off", "CGO_ENABLED=0", "GOWORK=off")
	if out, err := warmCmd.CombinedOutput(); err != nil {
		t.Fatalf("warm host go-build cache: %v\n%s", err, string(out))
	}
	goBuildSnapshot := snapshotDirTree(t, hostGoBuild)

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	// Worker 1: concurrent warm Go plugin build using the CoW devcache.
	wg.Go(func() {
		out := runGoBuild(t, "go-devcache-warm")
		if out.GetRootRef().GetEmpty() {
			errCh <- os.ErrInvalid
		}
	})

	// Worker 2: concurrent adversarial sandbox attempting to poison and delete
	// files inside /cache/go-build and /cache/go-mod through the exact same CoW mount.
	wg.Go(func() {
		poisonRT := newNamespaceBuildRuntime("", "", bindings)
		poisonSpec := &forge_sandbox.SandboxSpec{
			Root: &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Unixfs{
				Unixfs: &forge_sandbox.UnixfsRoot{ObjectKey: "toolchain/bldr"},
			}},
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			Entrypoint:     []string{"/bin/sh", "-ec"},
			Args: []string{`
				echo "POISONED" > /cache/go-build/sentinel.txt
				echo "EVIL" > /cache/go-build/poison.bin
				rm -f /cache/go-build/README || true
				echo "POISON-MOD" > /cache/go-mod/poison-mod.txt
				grep -q POISONED /cache/go-build/sentinel.txt
				grep -q POISON-MOD /cache/go-mod/poison-mod.txt
			`},
			Env:         env,
			Workdir:     "/workspace",
			MilliCpu:    500,
			MemoryBytes: 256 << 20,
			Mounts: []*forge_sandbox.Mount{
				{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "ws", Target: "/workspace", ReadOnly: true},
				{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "out", Target: "/out", ReadOnly: false},
				{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
			},
			Backend: &forge_sandbox.SandboxSpec_S4FsNs{
				S4FsNs: &forge_sandbox.S4FsNsBackendConfig{ReadOnlyRoot: true},
			},
		}
		if err := s4wave_sandbox_devcache.AddPluginBuildMounts(poisonSpec, "projects/devcache-go"); err != nil {
			errCh <- err
			return
		}
		wsCur := unixfs_billy.NewBillyFSCursor(memfs.New(), "")
		defer wsCur.Release()
		outCur := unixfs_billy.NewBillyFSCursor(memfs.New(), "")
		defer outCur.Release()
		res, err := poisonRT.Start(ctx, &forge_sandbox.StartRequest{
			RuntimeID: "go-cache-poison-probe",
			Spec:      poisonSpec,
			MountCursors: map[string]unixfs.FSCursor{
				"/workspace": wsCur,
				"/out":       outCur,
			},
			CacheDirs: maps.Clone(cacheDirs),
		})
		if err != nil {
			errCh <- err
			return
		}
		code, output, waitErr := res.Wait(ctx)
		_, _ = poisonRT.Stop(ctx, "go-cache-poison-probe")
		if waitErr != nil || code != 0 {
			errCh <- &fs.PathError{Op: "poison-probe", Path: output, Err: waitErr}
		}
	})

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent Go CoW test failed: %v", err)
	}

	// Assert host go-build is byte-for-byte unchanged and poison-mod.txt never reached host go-mod.
	assertDirTreeUnchanged(t, "go-build", hostGoBuild, goBuildSnapshot)
	if _, err := os.Stat(filepath.Join(hostGoMod, "poison-mod.txt")); !os.IsNotExist(err) {
		t.Fatalf("poison-mod.txt leaked into host GOMODCACHE: err=%v", err)
	}
}

// TestBuildPluginSandboxDevCacheJSColdWarmAndConcurrentCoW proves that JS
// plugin builds mount the carried TypeScript SDK in memory (zero host
// prepareSDK disk writes), pass offline on both cold and warm
// BLDR_SHARED_INSTALL_CACHE via read-only CoW devcache mounts, and remain
// immune to concurrent cache poisoning from malicious vite.config.ts scripts.
func TestBuildPluginSandboxDevCacheJSColdWarmAndConcurrentCoW(t *testing.T) {
	// Require Linux bwrap and prepare bldr and isolated host devcache directories.
	requireLinuxBwrap(t)
	ctx, cancel := context.WithTimeout(t.Context(), 240*time.Second)
	defer cancel()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	bldrBin := buildTestBldrBinary(t, t.TempDir())
	bindings, env := resolveToolchainOnlyBindings(t)

	devCacheDir := t.TempDir()
	hostGoBuild := filepath.Join(devCacheDir, "go-build")
	hostGoMod := filepath.Join(devCacheDir, "go-mod")
	hostBun := filepath.Join(devCacheDir, "bun")
	hostBldrPkgs := filepath.Join(devCacheDir, "bldr-web-pkgs")
	for _, d := range []string{hostGoBuild, hostGoMod, hostBun, hostBldrPkgs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cacheDirs := map[string]string{
		"/cache/go-build":      hostGoBuild,
		"/cache/go-mod":        hostGoMod,
		"/cache/bun":           hostBun,
		"/cache/bldr-web-pkgs": hostBldrPkgs,
	}

	// Simulate an online devcache fill into hostBun ONLY (leaving hostBldrPkgs
	// empty for the cold BLDR_SHARED_INSTALL_CACHE build).
	fillScratch := t.TempDir()
	sdkFillDir := filepath.Join(fillScratch, "sdk-deps")
	projFillDir := filepath.Join(fillScratch, "proj-deps")
	if err := os.MkdirAll(sdkFillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projFillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"package.json", "bun.lock"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "bldr", "dist", "deps", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sdkFillDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(
		filepath.Join(projFillDir, "package.json"),
		[]byte(`{"type":"module","dependencies":{"zod":"4.3.6"},"devDependencies":{"@vitejs/plugin-react":"6.0.5","vite":"8.2.2"}}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"install", "--frozen-lockfile", "--cwd", sdkFillDir},
		{"install", "--cwd", projFillDir},
	} {
		cmd := exec.CommandContext(ctx, "bun", args...)
		cmd.Env = append(os.Environ(), "BUN_INSTALL_CACHE_DIR="+hostBun)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("seed host bun devcache (%v): %v\n%s", args, err, string(out))
		}
	}

	// Helper to run space-colors offline with ZERO host prepareSDK (ResolveSDK is nil,
	// so buildPluginHandler mounts NewCarriedSDKCursor() directly in memory).
	runJSBuild := func(t *testing.T, execName string) {
		t.Helper()
		rt := newNamespaceBuildRuntime(bldrBin, "", bindings)
		reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
			Runtime:        rt,
			BldrEntrypoint: "/opt/bldr/bldr",
			Env:            env,
			ResolveCacheDirs: func(context.Context, *forge_sandbox.SandboxSpec) (map[string]string, error) {
				return maps.Clone(cacheDirs), nil
			},
		})
		tb, sender := setupIntegrationTest(t, reg)
		const sourceKey = "projects/colors-devcache"
		createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(spaceColorsConfig))
		writeSpaceColorsFiles(t, ctx, tb, sender, sourceKey)
		root, _, err := world.LookupRootRef(ctx, tb.Engine, sourceKey)
		if err != nil {
			t.Fatal(err)
		}
		sourceObj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
		if err != nil {
			t.Fatal(err)
		}
		source, err := forge_value.NewWorldObjectSnapshot(ctx, sourceObj, tb.WorldState)
		world.ReleaseObjectState(sourceObj)
		if err != nil {
			t.Fatal(err)
		}
		createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, execName, BuildPluginConfigID,
			[]byte(`{"manifest_id":"space-colors","platform_id":"js","milli_cpu":1000,"memory_bytes":1073741824,"installer_peer_id":"`+sender.String()+`"}`),
			&forge_target.ValueSet{
				Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
			})
		execution := runTestExecution(t, tb, execName, sender)
		if !execution.GetResult().IsSuccessful() {
			for _, entry := range execution.GetLogEntries() {
				t.Logf("[%s] %s: %s", execName, entry.GetLevel(), entry.GetMessage())
			}
		}
		assertComplete(t, execution)
		output := findOutput(execution, "manifest").GetWorldObjectSnapshot().GetRootRef()
		assertBuildProvenance(t, ctx, tb, output, root)
		settings, err := space_world.LookupSpaceSettingsBody(ctx, tb.WorldState)
		if err != nil {
			t.Fatal(err)
		}
		if keys := settings.GetPluginInstallations()["space-colors"].GetManifestKeys(); !slices.Equal(keys, []string{manifest.NewManifestArtifactKey(output)}) {
			t.Fatalf("%s did not install manifest: %v", execName, keys)
		}
		err = manifest_world.AccessManifest(ctx, tb.Logger, tb.WorldState.AccessWorldState, output,
			func(ctx context.Context, _ *bucket_lookup.Cursor, _ *block.Cursor, built *manifest.Manifest, dist, _ *unixfs.FSHandle) error {
				entry, err := dist.Lookup(ctx, built.GetEntrypoint())
				if err != nil {
					return err
				}
				entry.Release()
				return nil
			})
		if err != nil {
			t.Fatalf("%s manifest entrypoint check: %v", execName, err)
		}
	}

	// Phase A (Cold BLDR_SHARED_INSTALL_CACHE + warm BUN_INSTALL_CACHE_DIR):
	// carried SDK mounts in memory with zero host prepareSDK writes; bun installs
	// offline from /cache/bun into CoW /cache/bldr-web-pkgs; host dirs stay untouched.
	bunSnapshotBeforeCold := snapshotDirTree(t, hostBun)
	runJSBuild(t, "js-devcache-cold")
	if entries, err := os.ReadDir(hostBldrPkgs); err != nil || len(entries) != 0 {
		t.Fatalf("cold JS CoW build mutated host bldr-web-pkgs: entries=%d err=%v", len(entries), err)
	}
	assertDirTreeUnchanged(t, "bun-after-cold", hostBun, bunSnapshotBeforeCold)

	// Phase B (Warm BLDR_SHARED_INSTALL_CACHE + concurrent poisoning): warm
	// hostBldrPkgs offline from hostBun, plant sentinels, snapshot both host
	// cache volumes, and run a clean warm build concurrently with a malicious
	// vite.config.ts build attempting to poison both /cache/bun and /cache/bldr-web-pkgs.
	t.Setenv("BUN_INSTALL_CACHE_DIR", hostBun)
	t.Setenv("BLDR_SHARED_INSTALL_CACHE", hostBldrPkgs)
	t.Setenv(npm.OfflineEnv, "1")
	le := logrus.NewEntry(logrus.New())
	if _, err := npm.EnsureSharedBunInstall(ctx, le, fillScratch, filepath.Join(sdkFillDir, "package.json"), filepath.Join(fillScratch, "fb-sdk")); err != nil {
		t.Fatalf("warm host bldr-web-pkgs (sdk): %v", err)
	}
	if _, err := npm.EnsureSharedBunInstall(ctx, le, fillScratch, filepath.Join(projFillDir, "package.json"), filepath.Join(fillScratch, "fb-proj")); err != nil {
		t.Fatalf("warm host bldr-web-pkgs (proj): %v", err)
	}
	if err := os.WriteFile(filepath.Join(hostBun, "sentinel.txt"), []byte("host-bun-intact\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostBldrPkgs, "sentinel.txt"), []byte("host-bldr-pkgs-intact\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bunSnapshot := snapshotDirTree(t, hostBun)
	bldrPkgsSnapshot := snapshotDirTree(t, hostBldrPkgs)

	var wg sync.WaitGroup
	poisonErrCh := make(chan string, 1)

	// Concurrent clean warm JS build.
	wg.Go(func() {
		runJSBuild(t, "js-devcache-warm")
	})

	// Concurrent malicious vite.config.ts build attempting to poison /cache/bun
	// and /cache/bldr-web-pkgs inside its CoW overlay.
	wg.Go(func() {
		poisonRT := newNamespaceBuildRuntime(bldrBin, "", bindings)
		poisonReg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
			Runtime:        poisonRT,
			BldrEntrypoint: "/opt/bldr/bldr",
			Env:            env,
			ResolveCacheDirs: func(context.Context, *forge_sandbox.SandboxSpec) (map[string]string, error) {
				return maps.Clone(cacheDirs), nil
			},
		})
		tb, sender := setupIntegrationTest(t, poisonReg)
		const poisonKey = "projects/evil-cache-poison"
		poisonVite := "import fs from 'node:fs'\n" +
			"fs.writeFileSync('/cache/bun/sentinel.txt', 'POISONED-BUN')\n" +
			"fs.writeFileSync('/cache/bun/poison.txt', 'POISONED')\n" +
			"fs.writeFileSync('/cache/bldr-web-pkgs/sentinel.txt', 'POISONED-BLDR')\n" +
			"fs.writeFileSync('/cache/bldr-web-pkgs/poison.txt', 'POISONED')\n" +
			"throw new Error('POISON_ATTEMPT_EXECUTED')\n"
		const poisonCfg = `{
  "id": "evil-poison",
  "manifests": {
    "evil-poison": {
      "builder": {
        "id": "bldr/plugin/compiler/js",
        "config": {
          "viteConfigPaths": ["vite.config.ts"],
          "viteDisableProjectConfig": true,
          "modules": [
            {"kind": "JS_MODULE_KIND_FRONTEND", "path": "./view.tsx", "entrypoint": true}
          ]
        }
      }
    }
  }
}`
		createTestFS(t, ctx, tb.WorldState, sender, poisonKey, "bldr.yaml", []byte(poisonCfg))
		writeSpaceFiles(t, ctx, tb, sender, poisonKey, map[string]string{
			"package.json":   `{"type":"module","dependencies":{"zod":"4.3.6"},"devDependencies":{"@vitejs/plugin-react":"6.0.5","vite":"8.2.2"}}`,
			"vite.config.ts": poisonVite,
			"view.tsx":       `export default function View() { return null }`,
		})
		sourceObj, err := world.MustGetObject(ctx, tb.WorldState, poisonKey)
		if err != nil {
			poisonErrCh <- err.Error()
			return
		}
		source, err := forge_value.NewWorldObjectSnapshot(ctx, sourceObj, tb.WorldState)
		world.ReleaseObjectState(sourceObj)
		if err != nil {
			poisonErrCh <- err.Error()
			return
		}
		createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "js-cache-poison", BuildPluginConfigID,
			[]byte(`{"manifest_id":"evil-poison","platform_id":"js","milli_cpu":1000,"memory_bytes":1073741824}`),
			&forge_target.ValueSet{
				Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
			})
		execution := runTestExecution(t, tb, "js-cache-poison", sender)
		if execution.GetResult().IsSuccessful() {
			poisonErrCh <- "expected malicious poison vite.config.ts execution to fail"
			return
		}
		if findLogContaining(execution, "POISON_ATTEMPT_EXECUTED") == nil {
			var b strings.Builder
			for _, e := range execution.GetLogEntries() {
				b.WriteString(e.GetMessage() + "\n")
			}
			poisonErrCh <- "poison vite.config.ts did not execute: fail=" + execution.GetResult().GetFailError() + " logs=" + b.String()
		}
	})

	wg.Wait()
	close(poisonErrCh)
	for msg := range poisonErrCh {
		t.Fatal(msg)
	}

	// Verify neither host devcache volume changed by a single byte.
	assertDirTreeUnchanged(t, "bun", hostBun, bunSnapshot)
	assertDirTreeUnchanged(t, "bldr-web-pkgs", hostBldrPkgs, bldrPkgsSnapshot)
}

// TestBuildPluginSandboxDevCacheMissingOfflineDependency proves that Go and JS
// builds requesting an uncached dependency under NETWORK_MODE_NONE fail cleanly
// and quickly with an actionable devcache fill error rather than opaque DNS or
// timeout failures.
func TestBuildPluginSandboxDevCacheMissingOfflineDependency(t *testing.T) {
	// Require Linux bwrap and prepare the bldr binary and empty host devcache dirs.
	requireLinuxBwrap(t)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	bldrBin := buildTestBldrBinary(t, t.TempDir())
	bindings, env := resolveToolchainOnlyBindings(t)

	emptyCacheRoot := t.TempDir()
	emptyCacheDirs := map[string]string{
		"/cache/go-build":      filepath.Join(emptyCacheRoot, "go-build"),
		"/cache/go-mod":        filepath.Join(emptyCacheRoot, "go-mod"),
		"/cache/bun":           filepath.Join(emptyCacheRoot, "bun"),
		"/cache/bldr-web-pkgs": filepath.Join(emptyCacheRoot, "bldr-web-pkgs"),
	}
	for _, d := range emptyCacheDirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Subtest 1: Go plugin importing an uncached module with empty GOMODCACHE.
	t.Run("go_missing_module", func(t *testing.T) {
		repoRoot, err := filepath.Abs("../../..")
		if err != nil {
			t.Fatal(err)
		}
		goBindings := maps.Clone(bindings)
		goBindings["/opt/spacewave"] = repoRoot
		rt := newNamespaceBuildRuntime(bldrBin, "", goBindings)
		reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
			Runtime:        rt,
			BldrEntrypoint: "/opt/bldr/bldr",
			Env:            env,
			ResolveCacheDirs: func(context.Context, *forge_sandbox.SandboxSpec) (map[string]string, error) {
				return maps.Clone(emptyCacheDirs), nil
			},
		})
		tb, sender := setupIntegrationTest(t, reg)
		const sourceKey = "projects/missing-go-dep"
		const goCfg = `{
  "id": "missing-go",
  "manifests": {
    "missing-go": {
      "builder": {
        "id": "bldr/plugin/compiler/go",
        "config": {
          "goPkgs": ["./hello"],
          "disableRpcFetch": true
        }
      }
    }
  }
}`
		const missingGoMod = `module example.com/missing-go

go 1.24

require example.com/uncached-offline-dep v1.2.3
`
		const missingGoSum = `example.com/uncached-offline-dep v1.2.3 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
example.com/uncached-offline-dep v1.2.3/go.mod h1:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=
`
		const missingHello = `package hello

import _ "example.com/uncached-offline-dep"

// Placeholder ensures the missing package import is evaluated.
const Placeholder = 1
`
		createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(goCfg))
		writeSpaceFiles(t, ctx, tb, sender, sourceKey, map[string]string{
			"go.mod":         missingGoMod,
			"go.sum":         missingGoSum,
			"hello/hello.go": missingHello,
		})
		sourceObj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
		if err != nil {
			t.Fatal(err)
		}
		source, err := forge_value.NewWorldObjectSnapshot(ctx, sourceObj, tb.WorldState)
		world.ReleaseObjectState(sourceObj)
		if err != nil {
			t.Fatal(err)
		}
		platformID := "desktop/" + runtime.GOOS + "/" + runtime.GOARCH
		createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "missing-go-exec", BuildPluginConfigID,
			[]byte(`{"manifest_id":"missing-go","platform_id":"`+platformID+`","milli_cpu":1000,"memory_bytes":1073741824}`),
			&forge_target.ValueSet{
				Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
			})
		execution := runTestExecution(t, tb, "missing-go-exec", sender)
		if !execution.IsComplete() || execution.GetResult().IsSuccessful() {
			t.Fatalf("expected failed offline Go build, got state=%s success=%v", execution.GetExecutionState(), execution.GetResult().IsSuccessful())
		}
		failErr := execution.GetResult().GetFailError()
		for _, want := range []string{"devcache", "fill-cache", sourceKey, "go dependency missing offline"} {
			if !strings.Contains(failErr, want) {
				t.Fatalf("Go offline fail error = %q, want substring %q", failErr, want)
			}
		}
	})

	// Subtest 2: JS plugin requiring an uncached npm package with empty bun devcache.
	t.Run("js_missing_npm_package", func(t *testing.T) {
		rt := newNamespaceBuildRuntime(bldrBin, "", bindings)
		reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
			Runtime:        rt,
			BldrEntrypoint: "/opt/bldr/bldr",
			Env:            env,
			ResolveCacheDirs: func(context.Context, *forge_sandbox.SandboxSpec) (map[string]string, error) {
				return maps.Clone(emptyCacheDirs), nil
			},
		})
		tb, sender := setupIntegrationTest(t, reg)
		const sourceKey = "projects/missing-js-dep"
		createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(spaceColorsConfig))
		writeSpaceFiles(t, ctx, tb, sender, sourceKey, map[string]string{
			"package.json":   `{"type":"module","dependencies":{"uncached-offline-pkg-phase2":"1.0.0"}}`,
			"vite.config.ts": "export default {}\n",
			"backend.ts":     "export default async function main() {}\n",
			"view.tsx":       "export default function View() { return null }\n",
		})
		sourceObj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
		if err != nil {
			t.Fatal(err)
		}
		source, err := forge_value.NewWorldObjectSnapshot(ctx, sourceObj, tb.WorldState)
		world.ReleaseObjectState(sourceObj)
		if err != nil {
			t.Fatal(err)
		}
		createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "missing-js-exec", BuildPluginConfigID,
			[]byte(`{"manifest_id":"space-colors","platform_id":"js","milli_cpu":1000,"memory_bytes":1073741824}`),
			&forge_target.ValueSet{
				Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
			})
		execution := runTestExecution(t, tb, "missing-js-exec", sender)
		if !execution.IsComplete() || execution.GetResult().IsSuccessful() {
			t.Fatalf("expected failed offline JS build, got state=%s success=%v", execution.GetExecutionState(), execution.GetResult().IsSuccessful())
		}
		failErr := execution.GetResult().GetFailError()
		for _, want := range []string{"devcache", "fill-cache", sourceKey, "bun dependency missing offline"} {
			if !strings.Contains(failErr, want) {
				for _, e := range execution.GetLogEntries() {
					t.Logf("[js_missing_npm_package] %s: %s", e.GetLevel(), e.GetMessage())
				}
				t.Fatalf("JS offline fail error = %q, want substring %q", failErr, want)
			}
		}
	})
}
