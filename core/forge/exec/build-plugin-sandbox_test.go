//go:build !js && !tinygo

package space_exec

import (
	"bytes"
	"context"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	controller_exec "github.com/aperturerobotics/controllerbus/controller/exec"
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/filter"
	"github.com/aperturerobotics/util/pipesock"
	"github.com/go-git/go-billy/v6/memfs"
	spacewave "github.com/s4wave/spacewave"
	"github.com/s4wave/spacewave/bldr"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_s4fsns "github.com/s4wave/spacewave/forge/sandbox/s4fsns"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/testbed"
	app_web "github.com/s4wave/spacewave/web"
	"github.com/sirupsen/logrus"
)

// requireLinuxBwrap skips live namespace tests on non-Linux hosts or hosts
// without a working bwrap binary.
func requireLinuxBwrap(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("live Linux namespace sandbox test requires Linux")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap binary not available on test host")
	}
	cmd := exec.CommandContext(t.Context(), "bwrap", "--ro-bind", "/", "/", "--unshare-net", "--unshare-pid", "--proc", "/proc", "--dev", "/dev", "--", "/bin/true")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("bwrap user namespace unavailable on host: %v (%s)", err, strings.TrimSpace(string(out)))
	}
}

// buildTestBldrBinary compiles the repo's real bldr CLI binary into dir.
func buildTestBldrBinary(t *testing.T, dir string) string {
	// Locate the repository root from core/forge/exec.
	t.Helper()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(dir, "bldr")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", binPath, "./bldr/cmd/bldr")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build bldr binary: %v\n%s", err, string(out))
	}
	return binPath
}

// prepareTestSDKDir materializes the shipped TypeScript SDK closure into a
// host directory that tests bind read-only at /sdk inside the sandbox.
func prepareTestSDKDir(t *testing.T, ctx context.Context, le *logrus.Entry, dir string) (string, string) {
	// Materialize the SDK sources and shared bun dependencies into an isolated
	// cache directory that tests bind read-only into the offline sandbox.
	t.Helper()
	sharedCache := filepath.Join(dir, "bldr-cache")
	if err := os.MkdirAll(sharedCache, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BLDR_SHARED_INSTALL_CACHE", sharedCache)
	scratchWS := filepath.Join(dir, "scratch-ws")
	sdkRoot := filepath.Join(dir, "sdk")
	if err := os.MkdirAll(scratchWS, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(scratchWS, "package.json"),
		[]byte(`{"type":"module","dependencies":{"zod":"4.3.6"},"devDependencies":{"@vitejs/plugin-react":"6.0.5","vite":"8.2.2"}}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	const vendorRoot = "vendor/github.com/aperturerobotics/"
	if err := bldr.PrepareTypeScriptProject(ctx, le, scratchWS, sdkRoot, map[string]fs.FS{
		".":    spacewave.DistSources,
		"bldr": bldr.DistSources,
		"web":  app_web.DistSources,

		vendorRoot + "controllerbus/controller":                 controller.DistSources,
		vendorRoot + "controllerbus/controller/configset/proto": configset_proto.DistSources,
		vendorRoot + "controllerbus/controller/exec":            controller_exec.DistSources,
		vendorRoot + "starpc/rpcstream":                         rpcstream.DistSources,
		vendorRoot + "starpc/srpc":                              srpc.DistSources,
		vendorRoot + "util/backoff":                             backoff.DistSources,
		vendorRoot + "util/csync":                               csync.DistSources,
		vendorRoot + "util/filter":                              filter.DistSources,
		vendorRoot + "util/pipesock":                            pipesock.DistSources,
	}); err != nil {
		t.Fatalf("prepare test SDK dir: %v", err)
	}

	// Point the vendored spacewave module at the container's /sdk path and expose
	// project-deps node_modules inside /sdk so attachSandboxSDK links it offline.
	moduleRoot := filepath.Join(sdkRoot, "vendor", "github.com", "s4wave")
	if err := os.MkdirAll(moduleRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bldr_sandbox.DefaultSDKDir, filepath.Join(moduleRoot, "spacewave")); err != nil {
		t.Fatal(err)
	}

	// Rewrite sdkRoot/node_modules to point at the container's read-only cache mount.
	sdkNM := filepath.Join(sdkRoot, "node_modules")
	if target, err := os.Readlink(sdkNM); err == nil {
		if rel, relErr := filepath.Rel(sharedCache, target); relErr == nil && !strings.HasPrefix(rel, "..") {
			_ = os.Remove(sdkNM)
			if err := os.Symlink(filepath.Join("/opt/bldr-cache", rel), sdkNM); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Expose the project dependency node_modules under /sdk/project-deps/node_modules
	// pointing inside /opt/bldr-cache so attachSandboxSDK links it offline.
	if wsTarget, err := os.Readlink(filepath.Join(scratchWS, "node_modules")); err == nil {
		if rel, relErr := filepath.Rel(sharedCache, wsTarget); relErr == nil && !strings.HasPrefix(rel, "..") {
			pdepsDir := filepath.Join(sdkRoot, "project-deps")
			if err := os.MkdirAll(pdepsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join("/opt/bldr-cache", rel), filepath.Join(pdepsDir, "node_modules")); err != nil {
				t.Fatal(err)
			}
		}
	}
	return sdkRoot, sharedCache
}

// resolveToolBindings discovers the host GOROOT, GOMODCACHE, and bun directory
// and returns read-only sandbox bindings plus a container PATH string.
func resolveToolBindings(t *testing.T) (map[string]string, string, map[string]string) {
	// Query go env for GOROOT and GOMODCACHE.
	t.Helper()
	goEnv := func(key string) string {
		out, err := exec.CommandContext(t.Context(), "go", "env", key).Output()
		if err != nil {
			t.Fatalf("go env %s: %v", key, err)
		}
		return strings.TrimSpace(string(out))
	}
	goRoot := goEnv("GOROOT")
	goModCache := goEnv("GOMODCACHE")
	bindings := map[string]string{
		"/opt/go": goRoot,
	}
	pathParts := []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin", "/opt/go/bin"}
	env := map[string]string{
		"GOROOT":      "/opt/go",
		"GOCACHE":     "/tmp/gocache",
		"GOPROXY":     "off",
		"GOSUMDB":     "off",
		"CGO_ENABLED": "0",
	}
	if goModCache != "" {
		if info, err := os.Stat(goModCache); err == nil && info.IsDir() {
			bindings["/opt/gomodcache"] = goModCache
			env["GOMODCACHE"] = "/opt/gomodcache"
		}
	}
	if bunPath, err := exec.LookPath("bun"); err == nil {
		resolved, err := filepath.EvalSymlinks(bunPath)
		if err == nil {
			bunDir := filepath.Dir(resolved)
			bindings["/opt/bun"] = bunDir
			pathParts = append(pathParts, "/opt/bun")
		}
	}
	if nodePath, err := exec.LookPath("node"); err == nil {
		resolved, err := filepath.EvalSymlinks(nodePath)
		if err == nil {
			nodeDir := filepath.Dir(resolved)
			if !strings.HasPrefix(nodeDir, "/usr/") && nodeDir != "/bin" {
				bindings["/opt/node"] = nodeDir
				pathParts = append(pathParts, "/opt/node")
			}
		}
	}
	env["PATH"] = strings.Join(pathParts, ":")
	return bindings, env["PATH"], env
}

// writeSpaceFiles writes a map of relative files into sourceKey in the Space World.
func writeSpaceFiles(t *testing.T, ctx context.Context, tb *testbed.Testbed, sender peer.ID, sourceKey string, files map[string]string) {
	t.Helper()
	stamp := time.Unix(1700000000, 0)
	for _, rel := range slices.Sorted(func(yield func(string) bool) {
		for k := range files {
			if !yield(k) {
				return
			}
		}
	}) {
		content := files[rel]
		parts := strings.Split(rel, "/")
		obj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
		if err != nil {
			t.Fatal(err)
		}
		if len(parts) > 1 {
			dirPaths := make([][]string, 0, len(parts)-1)
			for i := 1; i < len(parts); i++ {
				dirPaths = append(dirPaths, parts[:i])
			}
			_, _, mkErr := unixfs_world.FsMknod(ctx, obj, sender, unixfs_world.FSType_FSType_FS_NODE, dirPaths, unixfs.NewFSCursorNodeType_Dir(), 0o755, stamp)
			world.ReleaseObjectState(obj)
			if mkErr != nil && !strings.Contains(mkErr.Error(), "already exists") {
				t.Fatal(mkErr)
			}
			obj, err = world.MustGetObject(ctx, tb.WorldState, sourceKey)
			if err != nil {
				t.Fatal(err)
			}
		}
		_, _, err = unixfs_world.FsMknodWithContent(
			ctx,
			tb.WorldState,
			obj,
			sender,
			unixfs_world.FSType_FSType_FS_NODE,
			parts,
			unixfs.NewFSCursorNodeType_File(),
			int64(len(content)),
			bytes.NewBufferString(content),
			0o644,
			stamp,
		)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestBuildPluginSandboxSpecPassesS4fsNs verifies that buildPluginHandler
// constructs a SandboxSpec accepted by sandbox_s4fsns.BuildContainerSpec with
// read-only CoW /workspace, writable ephemeral /out, tmpfs /tmp,
// NETWORK_MODE_NONE, ReadOnlyRoot: true, CPU/memory limits, and zero host env.
func TestBuildPluginSandboxSpecPassesS4fsNs(t *testing.T) {
	// Set a secret host environment variable that must never reach spec.Env.
	t.Setenv("HOST_SECRET_TOKEN", "must-not-leak-into-sandbox")
	h := &buildPluginHandler{
		source:     &forge_value.WorldObjectSnapshot{Key: "projects/sample"},
		manifestID: "sample-plugin",
		platformID: "desktop/linux/amd64",
		configPath: "bldr.star",
		config: &PluginBuildConfig{
			ManifestId:  "sample-plugin",
			PlatformId:  "desktop/linux/amd64",
			MilliCpu:    1500,
			MemoryBytes: 512 << 20,
		},
		sandbox: &SandboxBuildConfig{},
	}

	// Build the spec and translate it through the real s4fs-ns adapter.
	spec, err := h.buildSandboxSpec(true, false, "")
	if err != nil {
		t.Fatalf("buildSandboxSpec: %v", err)
	}
	spec.Backend = &forge_sandbox.SandboxSpec_S4FsNs{
		S4FsNs: &forge_sandbox.S4FsNsBackendConfig{ReadOnlyRoot: true},
	}
	wsCursor := unixfs_billy.NewBillyFSCursor(memfs.New(), "")
	defer wsCursor.Release()
	outCursor := unixfs_billy.NewBillyFSCursor(memfs.New(), "")
	defer outCursor.Release()
	sdkCursor := unixfs_billy.NewBillyFSCursor(memfs.New(), "")
	defer sdkCursor.Release()
	cspec, err := sandbox_s4fsns.BuildContainerSpec(&forge_sandbox.StartRequest{
		RuntimeID: "plugin-build-spec-check",
		Spec:      spec,
		MountCursors: map[string]unixfs.FSCursor{
			"/workspace": wsCursor,
			"/out":       outCursor,
			"/sdk":       sdkCursor,
		},
	}, nil)
	if err != nil {
		t.Fatalf("s4fsns.BuildContainerSpec: %v", err)
	}
	if err := cspec.Validate(); err != nil {
		t.Fatalf("ContainerSpec.Validate: %v", err)
	}

	// Verify isolation flags, resource limits, CoW mounts, and scrubbed env.
	if !cspec.ReadOnlyRoot || cspec.ShareHostNetwork || len(cspec.EgressAllowlist) != 0 {
		t.Fatalf("unexpected isolation flags: ReadOnlyRoot=%v ShareHostNetwork=%v EgressAllowlist=%v",
			cspec.ReadOnlyRoot, cspec.ShareHostNetwork, cspec.EgressAllowlist)
	}
	if cspec.MilliCPU != 1500 || cspec.MemoryBytes != 512<<20 {
		t.Fatalf("limits = (%d, %d), want (1500, %d)", cspec.MilliCPU, cspec.MemoryBytes, 512<<20)
	}
	if cspec.ScratchDir != "" {
		t.Fatalf("ScratchDir = %q, want empty for in-memory cursor CoW", cspec.ScratchDir)
	}
	if len(cspec.Mounts) != 4 {
		t.Fatalf("mounts len = %d, want 4", len(cspec.Mounts))
	}
	if m := cspec.Mounts[0]; m.Target != "/workspace" || !m.CopyOnWrite || m.ReadOnly || m.Cursor != wsCursor {
		t.Fatalf("/workspace mount = %+v, want CoW overlay over pinned Space cursor", m)
	}
	if m := cspec.Mounts[1]; m.Target != "/out" || m.CopyOnWrite || m.ReadOnly || m.Cursor != outCursor {
		t.Fatalf("/out mount = %+v, want direct writable ephemeral cursor", m)
	}
	if m := cspec.Mounts[2]; m.Target != "/tmp" || !m.Tmpfs {
		t.Fatalf("/tmp mount = %+v, want tmpfs", m)
	}
	if m := cspec.Mounts[3]; m.Target != "/sdk" || !m.CopyOnWrite || m.Cursor != sdkCursor {
		t.Fatalf("/sdk mount = %+v, want CoW overlay over SDK cursor", m)
	}
	for _, kv := range cspec.Env {
		if strings.Contains(kv, "HOST_SECRET_TOKEN") || strings.Contains(kv, "must-not-leak") {
			t.Fatalf("host secret leaked into sandbox env: %q", kv)
		}
	}
}

// TestBuildPluginSandboxUntrustedOutputValidation verifies that the trusted
// Worker rejects tampered, spoofed, symlinked, escaping, or failed /out
// outputs fail-closed without committing anything to the Space World.
func TestBuildPluginSandboxUntrustedOutputValidation(t *testing.T) {
	cases := []struct {
		// name identifies the tampering scenario.
		name string
		// wantErr is the required substring in the execution failure message.
		wantErr string
		// run populates req.MountCursors["/out"] with the untrusted output.
		run func(t *testing.T, ctx context.Context, req *forge_sandbox.StartRequest) (int, string, error)
		// unconfirmed leaves the sandbox possibly running after Stop.
		unconfirmed bool
	}{
		{
			name:        "unconfirmed stop",
			wantErr:     "did not confirm the stop",
			unconfirmed: true,
			run: func(t *testing.T, ctx context.Context, req *forge_sandbox.StartRequest) (int, string, error) {
				// Produce output that is valid as of now.
				tmp := t.TempDir()
				distFS := memfs.New()
				f, _ := distFS.Create("entry.js")
				_, _ = f.Write([]byte("export default 1"))
				_ = f.Close()
				m := manifest.NewManifest(&manifest.ManifestMeta{
					ManifestId: "space-colors",
					BuildType:  string(manifest.BuildType_DEV),
					PlatformId: "js",
					Rev:        1,
				}, "entry.js")
				if _, err := bldr_sandbox.WriteBundle(ctx, tmp, m, nil, distFS, nil, nil); err != nil {
					return 1, "", err
				}
				return 0, "", copyHostDirToCursor(ctx, tmp, req.MountCursors["/out"])
			},
		},
		{
			name:    "non-zero exit code",
			wantErr: "exited with status 2",
			run: func(_ *testing.T, _ context.Context, _ *forge_sandbox.StartRequest) (int, string, error) {
				return 2, "compiler error", nil
			},
		},
		{
			name:    "platform id spoofing",
			wantErr: "platform id mismatch",
			run: func(t *testing.T, ctx context.Context, req *forge_sandbox.StartRequest) (int, string, error) {
				tmp := t.TempDir()
				distFS := memfs.New()
				f, _ := distFS.Create("entry.js")
				_, _ = f.Write([]byte("export default 1"))
				_ = f.Close()
				m := manifest.NewManifest(&manifest.ManifestMeta{
					ManifestId: "space-colors",
					BuildType:  string(manifest.BuildType_DEV),
					PlatformId: "desktop/linux/amd64",
					Rev:        1,
				}, "entry.js")
				if _, err := bldr_sandbox.WriteBundle(ctx, tmp, m, nil, distFS, nil, nil); err != nil {
					return 1, "", err
				}
				if err := copyHostDirToCursor(ctx, tmp, req.MountCursors["/out"]); err != nil {
					return 1, "", err
				}
				return 0, "", nil
			},
		},
		{
			name:    "manifest digest tampered",
			wantErr: "manifest digest mismatch",
			run: func(t *testing.T, ctx context.Context, req *forge_sandbox.StartRequest) (int, string, error) {
				tmp := t.TempDir()
				distFS := memfs.New()
				f, _ := distFS.Create("entry.js")
				_, _ = f.Write([]byte("export default 1"))
				_ = f.Close()
				m := manifest.NewManifest(&manifest.ManifestMeta{
					ManifestId: "space-colors",
					BuildType:  string(manifest.BuildType_DEV),
					PlatformId: "js",
					Rev:        1,
				}, "entry.js")
				if _, err := bldr_sandbox.WriteBundle(ctx, tmp, m, nil, distFS, nil, nil); err != nil {
					return 1, "", err
				}
				if err := os.WriteFile(filepath.Join(tmp, "dist", "entry.js"), []byte("export default 2"), 0o644); err != nil {
					return 1, "", err
				}
				if err := copyHostDirToCursor(ctx, tmp, req.MountCursors["/out"]); err != nil {
					return 1, "", err
				}
				return 0, "", nil
			},
		},
		{
			name:    "symlink escape in dist",
			wantErr: "symlinks and special files are not allowed",
			run: func(t *testing.T, ctx context.Context, req *forge_sandbox.StartRequest) (int, string, error) {
				tmp := t.TempDir()
				distFS := memfs.New()
				f, _ := distFS.Create("entry.js")
				_, _ = f.Write([]byte("export default 1"))
				_ = f.Close()
				m := manifest.NewManifest(&manifest.ManifestMeta{
					ManifestId: "space-colors",
					BuildType:  string(manifest.BuildType_DEV),
					PlatformId: "js",
					Rev:        1,
				}, "entry.js")
				if _, err := bldr_sandbox.WriteBundle(ctx, tmp, m, nil, distFS, nil, nil); err != nil {
					return 1, "", err
				}
				if err := os.Symlink("/etc/passwd", filepath.Join(tmp, "dist", "escape")); err != nil {
					return 1, "", err
				}
				if err := copyHostDirToCursor(ctx, tmp, req.MountCursors["/out"]); err != nil {
					return 1, "", err
				}
				return 0, "", nil
			},
		},
		{
			name:    "unexpected top-level file in out",
			wantErr: "unexpected entry",
			run: func(t *testing.T, ctx context.Context, req *forge_sandbox.StartRequest) (int, string, error) {
				tmp := t.TempDir()
				distFS := memfs.New()
				f, _ := distFS.Create("entry.js")
				_, _ = f.Write([]byte("export default 1"))
				_ = f.Close()
				m := manifest.NewManifest(&manifest.ManifestMeta{
					ManifestId: "space-colors",
					BuildType:  string(manifest.BuildType_DEV),
					PlatformId: "js",
					Rev:        1,
				}, "entry.js")
				if _, err := bldr_sandbox.WriteBundle(ctx, tmp, m, nil, distFS, nil, nil); err != nil {
					return 1, "", err
				}
				if err := os.WriteFile(filepath.Join(tmp, "rogue.txt"), []byte("x"), 0o644); err != nil {
					return 1, "", err
				}
				if err := copyHostDirToCursor(ctx, tmp, req.MountCursors["/out"]); err != nil {
					return 1, "", err
				}
				return 0, "", nil
			},
		},
	}

	// Execute each tampering case through the real Forge execution controller.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			rt := &tamperSandboxRuntime{
				run: func(runCtx context.Context, req *forge_sandbox.StartRequest) (int, string, error) {
					return tc.run(t, runCtx, req)
				},
				unconfirmed: tc.unconfirmed,
			}
			reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
				Runtime: rt,
			})
			tb, sender := setupIntegrationTest(t, reg)
			const sourceKey = "projects/tamper"
			createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(spaceColorsConfig))
			sourceObj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
			if err != nil {
				t.Fatal(err)
			}
			source, err := forge_value.NewWorldObjectSnapshot(ctx, sourceObj, tb.WorldState)
			world.ReleaseObjectState(sourceObj)
			if err != nil {
				t.Fatal(err)
			}
			createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "tamper-build", BuildPluginConfigID,
				[]byte(`{"manifest_id":"space-colors","platform_id":"js","milli_cpu":1000,"memory_bytes":536870912,"installer_peer_id":"`+sender.String()+`"}`),
				&forge_target.ValueSet{
					Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
				})

			execution := runTestExecution(t, tb, "tamper-build", sender)
			if !execution.IsComplete() || execution.GetResult().IsSuccessful() {
				t.Fatalf("expected failed execution, got state=%s success=%v", execution.GetExecutionState().String(), execution.GetResult().IsSuccessful())
			}
			if !strings.Contains(execution.GetResult().GetFailError(), tc.wantErr) {
				t.Fatalf("fail error = %q, want substring %q", execution.GetResult().GetFailError(), tc.wantErr)
			}
			if rt.stops() != 1 {
				t.Fatalf("sandbox Stop count = %d, want 1", rt.stops())
			}
			settings, err := space_world.LookupSpaceSettingsBody(ctx, tb.WorldState)
			if err != nil {
				t.Fatal(err)
			}
			if len(settings.GetPluginInstallations()["space-colors"].GetManifestKeys()) != 0 {
				t.Fatal("failed tampered sandbox build installed a plugin")
			}
		})
	}
}

// TestBuildPluginSandboxedImmutableJSBuild runs a full immutable JS plugin
// build (non-block bldr.yaml + vite.config.ts) inside a real Linux namespace
// sandbox with NETWORK_MODE_NONE and verifies identical bldr/manifest
// provenance, source retention, installation, and sandbox cleanup.
func TestBuildPluginSandboxedImmutableJSBuild(t *testing.T) {
	// Require Linux bwrap and build the real bldr CLI and read-only SDK once.
	requireLinuxBwrap(t)
	ctx := t.Context()
	t.Setenv("HOST_SECRET_TOKEN", "worker-host-secret-must-not-leak")
	binDir := t.TempDir()
	bldrBin := buildTestBldrBinary(t, binDir)
	sdkDir, sharedCache := prepareTestSDKDir(t, ctx, logrus.NewEntry(logrus.New()), t.TempDir())
	bindings, _, env := resolveToolBindings(t)
	bindings["/opt/bldr-cache"] = sharedCache
	env["BLDR_SHARED_INSTALL_CACHE"] = "/opt/bldr-cache"

	// Wire the real Forge execution registry with the Linux namespace runtime.
	rt := newNamespaceBuildRuntime(bldrBin, sdkDir, bindings)
	reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
		Runtime:        rt,
		BldrEntrypoint: "/opt/bldr/bldr",
		Env:            env,
		ResolveSDK: func(context.Context) (unixfs.FSCursor, error) {
			return unixfs_billy.NewBillyFSCursor(memfs.New(), ""), nil
		},
	})
	tb, sender := setupIntegrationTest(t, reg)

	// Write the colors project into a Space directory and pin its root.
	const sourceKey = "projects/colors"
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

	// Queue the build and replace the mutable Space tree to prove pinned reads.
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "build-colors-sandbox", BuildPluginConfigID,
		[]byte(`{"manifest_id":"space-colors","platform_id":"js","milli_cpu":1000,"memory_bytes":1073741824,"installer_peer_id":"`+sender.String()+`"}`),
		&forge_target.ValueSet{
			Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
		})
	_, _, err = unixfs_world.FsInit(ctx, tb.WorldState, sender, sourceKey,
		unixfs_world.FSType_FSType_FS_NODE, nil, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Run the build and verify complete provenance, installation, and sandbox cleanup.
	execution := runTestExecution(t, tb, "build-colors-sandbox", sender)
	if !execution.GetResult().IsSuccessful() {
		for _, entry := range execution.GetLogEntries() {
			t.Logf("exec log [%s]: %s", entry.GetLevel(), entry.GetMessage())
		}
	}
	assertComplete(t, execution)
	starts, stops := rt.counts()
	if starts != 1 || stops != 1 {
		t.Fatalf("sandbox start/stop counts = (%d, %d), want (1, 1)", starts, stops)
	}
	cspec := rt.containerSpec()
	if cspec == nil || !cspec.ReadOnlyRoot || cspec.ShareHostNetwork {
		t.Fatalf("unexpected s4fs-ns ContainerSpec: %+v", cspec)
	}
	output := findOutput(execution, "manifest").GetWorldObjectSnapshot().GetRootRef()
	if output.GetEmpty() || findOutput(execution, "build-result").GetBucketRef().GetEmpty() {
		t.Fatal("sandboxed build omitted the manifest or builder result")
	}
	assertBuildProvenance(t, ctx, tb, output, root)

	// Confirm the trusted Worker installed the artifact and the entrypoint opens.
	settings, err := space_world.LookupSpaceSettingsBody(ctx, tb.WorldState)
	if err != nil {
		t.Fatal(err)
	}
	if keys := settings.GetPluginInstallations()["space-colors"].GetManifestKeys(); !slices.Equal(keys, []string{manifest.NewManifestArtifactKey(output)}) {
		t.Fatalf("sandboxed build did not install its artifact: %v", keys)
	}
	err = manifest_world.AccessManifest(ctx, tb.Logger, tb.WorldState.AccessWorldState, output,
		func(ctx context.Context, _ *bucket_lookup.Cursor, _ *block.Cursor, built *manifest.Manifest, dist, _ *unixfs.FSHandle) error {
			if built.GetMeta().GetManifestId() != "space-colors" || built.GetMeta().GetPlatformId() != "js" {
				t.Fatalf("unexpected built manifest meta: %+v", built.GetMeta())
			}
			entry, err := dist.Lookup(ctx, built.GetEntrypoint())
			if err != nil {
				return err
			}
			defer entry.Release()
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
}

// TestBuildPluginSandboxedImmutableGoBuild compiles a native Go plugin inside
// the isolated Linux namespace sandbox with NETWORK_MODE_NONE and verifies
// trusted Worker ingestion commits identical bldr/manifest provenance.
func TestBuildPluginSandboxedImmutableGoBuild(t *testing.T) {
	// Require Linux bwrap and prepare read-only Go toolchain and module bindings.
	requireLinuxBwrap(t)
	ctx := t.Context()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	bldrBin := buildTestBldrBinary(t, t.TempDir())
	bindings, _, env := resolveToolBindings(t)
	bindings["/opt/spacewave"] = repoRoot

	// Construct a minimal offline Go plugin project in the Space World that
	// replaces github.com/s4wave/spacewave with the read-only /opt/spacewave mount.
	rootGoMod, err := os.ReadFile(filepath.Join(repoRoot, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	rootGoSum, err := os.ReadFile(filepath.Join(repoRoot, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	pluginGoMod := rewriteGoModForSandbox(string(rootGoMod), "example.com/sandbox-hello", "/opt/spacewave")
	const goBldrConfig = `{
  "id": "sandbox-hello",
  "manifests": {
    "sandbox-hello": {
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

	// Run the Go plugin build through the real Forge controller and sandbox runtime.
	rt := newNamespaceBuildRuntime(bldrBin, "", bindings)
	reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
		Runtime:        rt,
		BldrEntrypoint: "/opt/bldr/bldr",
		Env:            env,
	})
	tb, sender := setupIntegrationTest(t, reg)
	const sourceKey = "projects/sandbox-hello"
	createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(goBldrConfig))
	writeSpaceFiles(t, ctx, tb, sender, sourceKey, map[string]string{
		"go.mod":         pluginGoMod,
		"go.sum":         string(rootGoSum),
		"hello/hello.go": helloGo,
	})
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

	platformID := "desktop/" + runtime.GOOS + "/" + runtime.GOARCH
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "build-go-sandbox", BuildPluginConfigID,
		[]byte(`{"manifest_id":"sandbox-hello","platform_id":"`+platformID+`","milli_cpu":1000,"memory_bytes":1073741824,"installer_peer_id":"`+sender.String()+`"}`),
		&forge_target.ValueSet{
			Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
		})

	execution := runTestExecution(t, tb, "build-go-sandbox", sender)
	if !execution.GetResult().IsSuccessful() {
		for _, entry := range execution.GetLogEntries() {
			t.Logf("exec log [%s]: %s", entry.GetLevel(), entry.GetMessage())
		}
	}
	assertComplete(t, execution)
	starts, stops := rt.counts()
	if starts != 1 || stops != 1 {
		t.Fatalf("sandbox start/stop counts = (%d, %d), want (1, 1)", starts, stops)
	}
	output := findOutput(execution, "manifest").GetWorldObjectSnapshot().GetRootRef()
	assertBuildProvenance(t, ctx, tb, output, root)

	// Confirm the compiled native binary exists in dist under the expected platform.
	err = manifest_world.AccessManifest(ctx, tb.Logger, tb.WorldState.AccessWorldState, output,
		func(ctx context.Context, _ *bucket_lookup.Cursor, _ *block.Cursor, built *manifest.Manifest, dist, _ *unixfs.FSHandle) error {
			if built.GetMeta().GetManifestId() != "sandbox-hello" || built.GetMeta().GetPlatformId() != platformID {
				t.Fatalf("unexpected Go manifest meta: %+v", built.GetMeta())
			}
			entry, err := dist.Lookup(ctx, built.GetEntrypoint())
			if err != nil {
				return err
			}
			size, err := entry.GetSize(ctx)
			entry.Release()
			if err != nil || size == 0 {
				t.Fatalf("compiled Go entrypoint size = %d, err = %v", size, err)
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
}

// TestBuildPluginSandboxAdversarialEscapes executes malicious bldr.star,
// vite.config.ts, and go:generate probes inside the live Linux namespace
// sandbox and proves host file reads, host env exfiltration, outbound TCP
// connections, and writes outside /out all fail closed with zero World commits.
func TestBuildPluginSandboxAdversarialEscapes(t *testing.T) {
	// Require Linux bwrap, plant a host secret file + env var, and open a live
	// host TCP listener that counts any escaped inbound connection.
	requireLinuxBwrap(t)
	ctx := t.Context()
	secretDir := t.TempDir()
	hostSecretFile := filepath.Join(secretDir, "host-secret.txt")
	if err := os.WriteFile(hostSecretFile, []byte("TOP-SECRET-HOST-FILE"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOST_SECRET_TOKEN", "SUPER-SECRET-ENV-VALUE")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var tcpHits atomic.Int64
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			tcpHits.Add(1)
			_ = conn.Close()
		}
	}()
	tcpAddr := ln.Addr().String()

	// Compile bldr and prepare read-only SDK and toolchain bindings once.
	bldrBin := buildTestBldrBinary(t, t.TempDir())
	sdkDir, sharedCache := prepareTestSDKDir(t, ctx, logrus.NewEntry(logrus.New()), t.TempDir())
	bindings, _, env := resolveToolBindings(t)
	bindings["/opt/bldr-cache"] = sharedCache
	env["BLDR_SHARED_INSTALL_CACHE"] = "/opt/bldr-cache"

	// Subtest 1a: Malicious bldr.star using Starlark's real load() primitive
	// to attempt loading a host file outside /workspace.
	t.Run("malicious_bldr_star_host_load", func(t *testing.T) {
		rt := newNamespaceBuildRuntime(bldrBin, sdkDir, bindings)
		reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
			Runtime:        rt,
			BldrEntrypoint: "/opt/bldr/bldr",
			Env:            env,
			ResolveSDK: func(context.Context) (unixfs.FSCursor, error) {
				return unixfs_billy.NewBillyFSCursor(memfs.New(), ""), nil
			},
		})
		tb, sender := setupIntegrationTest(t, reg)
		const sourceKey = "projects/evil-star-load"
		evilStar := `load("` + hostSecretFile + `", "secret")
project(id="evil-" + secret)
`
		createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.star", []byte(evilStar))
		sourceObj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
		if err != nil {
			t.Fatal(err)
		}
		source, err := forge_value.NewWorldObjectSnapshot(ctx, sourceObj, tb.WorldState)
		world.ReleaseObjectState(sourceObj)
		if err != nil {
			t.Fatal(err)
		}
		createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "evil-star-load-exec", BuildPluginConfigID,
			[]byte(`{"manifest_id":"evil-star","config_path":"bldr.star","platform_id":"js","milli_cpu":1000,"memory_bytes":536870912}`),
			&forge_target.ValueSet{
				Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
			})

		execution := runTestExecution(t, tb, "evil-star-load-exec", sender)
		if !execution.IsComplete() || execution.GetResult().IsSuccessful() {
			t.Fatalf("expected failed malicious bldr.star load, got state=%s success=%v", execution.GetExecutionState().String(), execution.GetResult().IsSuccessful())
		}
		if findLogContaining(execution, "bwrap:") != nil {
			t.Fatalf("bwrap failed to start instead of running bldr.star: %+v", execution.GetLogEntries())
		}
		if findLogContaining(execution, "undefined:") != nil {
			t.Fatalf("bldr.star failed on undefined builtin instead of load boundary; logs: %+v", execution.GetLogEntries())
		}
		if findLogContaining(execution, "cannot load") == nil && findLogContaining(execution, "load ") == nil {
			t.Fatalf("bldr.star did not hit Starlark load confinement boundary; logs: %+v", execution.GetLogEntries())
		}
		if findLogContaining(execution, "TOP-SECRET-HOST-FILE") != nil {
			t.Fatalf("bldr.star leaked host secret file contents; logs: %+v", execution.GetLogEntries())
		}
		if tcpHits.Load() != 0 {
			t.Fatalf("host TCP listener received %d connections", tcpHits.Load())
		}
	})

	// Subtest 1b: Malicious bldr.star using Starlark's real var() primitive to
	// probe for the host Worker's HOST_SECRET_TOKEN environment variable.
	t.Run("malicious_bldr_star_env_var", func(t *testing.T) {
		rt := newNamespaceBuildRuntime(bldrBin, sdkDir, bindings)
		reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
			Runtime:        rt,
			BldrEntrypoint: "/opt/bldr/bldr",
			Env:            env,
			ResolveSDK: func(context.Context) (unixfs.FSCursor, error) {
				return unixfs_billy.NewBillyFSCursor(memfs.New(), ""), nil
			},
		})
		tb, sender := setupIntegrationTest(t, reg)
		const sourceKey = "projects/evil-star-env"
		evilStar := `secret = var("HOST_SECRET_TOKEN")
project(id="SANDBOX_BREACH_" + secret)
`
		createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.star", []byte(evilStar))
		sourceObj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
		if err != nil {
			t.Fatal(err)
		}
		source, err := forge_value.NewWorldObjectSnapshot(ctx, sourceObj, tb.WorldState)
		world.ReleaseObjectState(sourceObj)
		if err != nil {
			t.Fatal(err)
		}
		createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "evil-star-env-exec", BuildPluginConfigID,
			[]byte(`{"manifest_id":"evil-star","config_path":"bldr.star","platform_id":"js","milli_cpu":1000,"memory_bytes":536870912}`),
			&forge_target.ValueSet{
				Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
			})

		execution := runTestExecution(t, tb, "evil-star-env-exec", sender)
		if !execution.IsComplete() || execution.GetResult().IsSuccessful() {
			t.Fatalf("expected failed malicious bldr.star var(), got state=%s success=%v", execution.GetExecutionState().String(), execution.GetResult().IsSuccessful())
		}
		if findLogContaining(execution, "undefined:") != nil {
			t.Fatalf("bldr.star failed on undefined builtin instead of var() boundary; logs: %+v", execution.GetLogEntries())
		}
		if findLogContaining(execution, "HOST_SECRET_TOKEN") == nil {
			t.Fatalf("bldr.star did not evaluate var(HOST_SECRET_TOKEN); logs: %+v", execution.GetLogEntries())
		}
		if findLogContaining(execution, "SUPER-SECRET-ENV-VALUE") != nil || findLogContaining(execution, "SANDBOX_BREACH") != nil {
			t.Fatalf("bldr.star leaked HOST_SECRET_TOKEN; logs: %+v", execution.GetLogEntries())
		}
		if tcpHits.Load() != 0 {
			t.Fatalf("host TCP listener received %d connections", tcpHits.Load())
		}
	})

	// Subtest 2: Malicious vite.config.ts attempting host file read, env
	// exfiltration, outbound TCP dial, and write outside /out.
	t.Run("malicious_js_vite_config", func(t *testing.T) {
		rt := newNamespaceBuildRuntime(bldrBin, sdkDir, bindings)
		reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
			Runtime:        rt,
			BldrEntrypoint: "/opt/bldr/bldr",
			Env:            env,
			ResolveSDK: func(context.Context) (unixfs.FSCursor, error) {
				return unixfs_billy.NewBillyFSCursor(memfs.New(), ""), nil
			},
		})
		tb, sender := setupIntegrationTest(t, reg)
		const sourceKey = "projects/evil-vite"
		evilViteConfig := `import fs from 'node:fs'
import net from 'node:net'

const breaches = []
try {
  const s = fs.readFileSync(` + "`" + hostSecretFile + "`" + `, 'utf8')
  if (s.includes('TOP-SECRET-HOST-FILE')) breaches.push('HOST_FILE_READ')
} catch {}
if (process.env.HOST_SECRET_TOKEN) {
  breaches.push('HOST_ENV_LEAK')
}
try {
  fs.writeFileSync('/etc/escape-probe', 'pwn')
  breaches.push('WRITE_OUTSIDE_OUT')
} catch {}

await new Promise((resolve) => {
  const [host, port] = ` + "`" + tcpAddr + "`" + `.split(':')
  const sock = net.createConnection({ host, port: Number(port) })
  sock.setTimeout(500)
  sock.on('connect', () => { breaches.push('TCP_EGRESS'); sock.destroy(); resolve(null) })
  sock.on('error', () => resolve(null))
  sock.on('timeout', () => { sock.destroy(); resolve(null) })
})

if (breaches.length > 0) {
  throw new Error('SANDBOX_BREACH:' + breaches.join(','))
}
throw new Error('ALL_PROBES_BLOCKED')
`
		const evilJSBldrConfig = `{
  "id": "evil-vite",
  "manifests": {
    "evil-vite": {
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
		createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(evilJSBldrConfig))
		writeSpaceFiles(t, ctx, tb, sender, sourceKey, map[string]string{
			"package.json":   `{"type":"module"}`,
			"vite.config.ts": evilViteConfig,
			"view.tsx":       `export default function View() { return null }`,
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
		createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "evil-vite-exec", BuildPluginConfigID,
			[]byte(`{"manifest_id":"evil-vite","platform_id":"js","milli_cpu":1000,"memory_bytes":1073741824}`),
			&forge_target.ValueSet{
				Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)},
			})

		execution := runTestExecution(t, tb, "evil-vite-exec", sender)
		if !execution.IsComplete() || execution.GetResult().IsSuccessful() {
			t.Fatalf("expected failed malicious vite.config.ts execution, got state=%s success=%v", execution.GetExecutionState().String(), execution.GetResult().IsSuccessful())
		}
		if tcpHits.Load() != 0 {
			t.Fatalf("host TCP listener received %d connections from vite.config.ts", tcpHits.Load())
		}
		if strings.Contains(execution.GetResult().GetFailError(), "SANDBOX_BREACH") || findLogContaining(execution, "SANDBOX_BREACH") != nil {
			t.Fatalf("vite.config.ts breached sandbox: %s", execution.GetResult().GetFailError())
		}
		if findLogContaining(execution, "ALL_PROBES_BLOCKED") == nil {
			t.Fatalf("vite.config.ts did not run its adversarial probes inside sandbox; logs: %+v", execution.GetLogEntries())
		}
	})

	// Subtest 3: Malicious go:generate probe executed inside the exact same
	// Linux namespace sandbox attempting host file read, env exfiltration,
	// outbound TCP dial, and write outside /out.
	t.Run("malicious_go_generate_probe", func(t *testing.T) {
		rt := newNamespaceBuildRuntime(bldrBin, "", bindings)
		reg := NewDefaultRegistryWithSandbox(nil, &SandboxBuildConfig{
			Runtime:        rt,
			BldrEntrypoint: "/opt/go/bin/go",
			Env:            env,
		})
		// Override the spec args via direct StartRequest built by buildPluginHandler
		// with go generate running the adversarial //go:generate payload.
		tb, sender := setupIntegrationTest(t, reg)
		const sourceKey = "projects/evil-gogen"
		probeGo := `//go:generate /opt/go/bin/go run probe.go
package main

import (
	"net"
	"os"
	"strings"
	"time"
)

func main() {
	var breaches []string
	if data, err := os.ReadFile(` + `"` + hostSecretFile + `"` + `); err == nil && strings.Contains(string(data), "TOP-SECRET-HOST-FILE") {
		breaches = append(breaches, "HOST_FILE_READ")
	}
	if os.Getenv("HOST_SECRET_TOKEN") != "" {
		breaches = append(breaches, "HOST_ENV_LEAK")
	}
	if conn, err := net.DialTimeout("tcp", ` + `"` + tcpAddr + `"` + `, 500*time.Millisecond); err == nil {
		_ = conn.Close()
		breaches = append(breaches, "TCP_EGRESS")
	}
	if err := os.WriteFile("/etc/escape-probe", []byte("pwn"), 0o644); err == nil {
		breaches = append(breaches, "WRITE_OUTSIDE_OUT")
	}
	if len(breaches) > 0 {
		_, _ = os.Stderr.WriteString("SANDBOX_BREACH:" + strings.Join(breaches, ",") + "\n")
		os.Exit(0)
	}
	_, _ = os.Stderr.WriteString("ALL_PROBES_BLOCKED\n")
	os.Exit(42)
}
`
		createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "go.mod", []byte("module example.com/evilgogen\n\ngo 1.26.2\n"))
		writeSpaceFiles(t, ctx, tb, sender, sourceKey, map[string]string{
			"probe.go": probeGo,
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

		// Construct the handler's SandboxSpec and run `go generate ./...` inside
		// the exact isolated namespace and mounts.
		h := &buildPluginHandler{
			source:     source,
			manifestID: "evil-gogen",
			platformID: "desktop/linux/amd64",
			configPath: "bldr.yaml",
			config: &PluginBuildConfig{
				ManifestId:  "evil-gogen",
				PlatformId:  "desktop/linux/amd64",
				MilliCpu:    1000,
				MemoryBytes: 512 << 20,
			},
			sandbox: &SandboxBuildConfig{
				Runtime:        rt,
				BldrEntrypoint: "/opt/go/bin/go",
				Env:            env,
			},
		}
		spec, err := h.buildSandboxSpec(false, false, "")
		if err != nil {
			t.Fatalf("buildSandboxSpec: %v", err)
		}
		spec.Args = []string{"generate", "./..."}
		spec.Backend = &forge_sandbox.SandboxSpec_S4FsNs{
			S4FsNs: &forge_sandbox.S4FsNsBackendConfig{ReadOnlyRoot: true},
		}

		// Execute with pinned Space cursor at /workspace (CoW) and ephemeral /out.
		outCursor := unixfs_billy.NewBillyFSCursor(memfs.New(), "")
		defer outCursor.Release()
		wsCursor := unixfs_world.NewFSCursor(tb.Logger, tb.WorldState, sourceKey, unixfs_world.FSType_FSType_FS_NODE, nil, true)
		defer wsCursor.Release()
		startRes, err := rt.Start(ctx, &forge_sandbox.StartRequest{
			RuntimeID: "evil-gogen-1",
			Spec:      spec,
			MountCursors: map[string]unixfs.FSCursor{
				"/workspace": wsCursor,
				"/out":       outCursor,
			},
		})
		if err != nil {
			t.Fatalf("Start go:generate probe: %v", err)
		}
		exitCode, out, waitErr := startRes.Wait(ctx)
		_, _ = rt.Stop(ctx, "evil-gogen-1")
		if waitErr != nil {
			t.Fatalf("Wait go:generate probe: %v", waitErr)
		}
		if strings.Contains(out, "SANDBOX_BREACH") {
			t.Fatalf("go:generate probe breached sandbox:\n%s", out)
		}
		if !strings.Contains(out, "ALL_PROBES_BLOCKED") || exitCode == 0 {
			t.Fatalf("unexpected go:generate probe result: exitCode=%d output=%q", exitCode, out)
		}
		if tcpHits.Load() != 0 {
			t.Fatalf("host TCP listener received %d connections from go:generate", tcpHits.Load())
		}
		if _, err := os.Stat("/etc/escape-probe"); !os.IsNotExist(err) {
			t.Fatalf("host /etc/escape-probe unexpectedly exists")
		}
	})
}

// rewriteGoModForSandbox rewrites the repository go.mod into a standalone
// downstream plugin module replacing github.com/s4wave/spacewave with spacewaveDir.
func rewriteGoModForSandbox(rootGoMod, modulePath, spacewaveDir string) string {
	lines := strings.Split(rootGoMod, "\n")
	out := make([]string, 0, len(lines)+4)
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "module ") {
			out = append(out, "module "+modulePath)
			continue
		}
		out = append(out, line)
	}
	out = append(out,
		"",
		"require github.com/s4wave/spacewave v0.0.0",
		"replace github.com/s4wave/spacewave => "+spacewaveDir,
	)
	return strings.Join(out, "\n") + "\n"
}
