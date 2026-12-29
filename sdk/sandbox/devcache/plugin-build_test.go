package s4wave_sandbox_devcache

import (
	"errors"
	"slices"
	"strings"
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// TestAddPluginBuildMounts verifies that AddPluginBuildMounts attaches all
// four read-only copy-on-write MOUNT_KIND_CACHE volumes and sets GOCACHE,
// GOMODCACHE, BUN_INSTALL_CACHE_DIR, and BLDR_SHARED_INSTALL_CACHE.
func TestAddPluginBuildMounts(t *testing.T) {
	// Assemble a minimal offline plugin build spec.
	spec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_OsRelease{
			OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: "os/dev"},
		}},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:     []string{"/usr/bin/bldr"},
		Workdir:        "/workspace",
		MilliCpu:       1000,
		MemoryBytes:    512 << 20,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "projects/sample", Target: "/workspace", ReadOnly: true},
		},
	}

	// Attach read-only CoW plugin build cache mounts and verify every target and env var.
	if err := AddPluginBuildMounts(spec, "projects/sample"); err != nil {
		t.Fatalf("AddPluginBuildMounts: %v", err)
	}
	wantEnv := map[string]string{
		"GOCACHE":                   "/cache/go-build",
		"GOMODCACHE":                "/cache/go-mod",
		"BUN_INSTALL_CACHE_DIR":     "/cache/bun",
		"BLDR_SHARED_INSTALL_CACHE": "/cache/bldr-web-pkgs",
	}
	for k, want := range wantEnv {
		if got := spec.GetEnv()[k]; got != want {
			t.Errorf("env %s = %q, want %q", k, got, want)
		}
	}
	for _, cache := range pluginBuildCaches {
		target := "/cache/" + cache.volume
		idx := slices.IndexFunc(spec.GetMounts(), func(m *forge_sandbox.Mount) bool {
			return m.GetTarget() == target
		})
		if idx < 0 {
			t.Fatalf("missing cache mount for %s", target)
		}
		m := spec.GetMounts()[idx]
		if m.GetKind() != forge_sandbox.MountKind_MOUNT_KIND_CACHE || !m.GetReadOnly() {
			t.Errorf("mount %s = kind=%s readOnly=%v, want MOUNT_KIND_CACHE ReadOnly=true", target, m.GetKind(), m.GetReadOnly())
		}
		if m.GetCache().GetRepoObjectKey() != "projects/sample" || m.GetCache().GetVolume().GetName() != cache.volume {
			t.Errorf("mount %s cache = %+v", target, m.GetCache())
		}
	}

	// Verify FillSpec converts read-only CoW plugin cache mounts into writable fill
	// mounts and preserves BLDR_SHARED_INSTALL_CACHE.
	fill, err := FillSpec(spec)
	if err != nil {
		t.Fatalf("FillSpec(plugin spec): %v", err)
	}
	if got := fill.GetEnv()["BLDR_SHARED_INSTALL_CACHE"]; got != "/cache/bldr-web-pkgs" {
		t.Errorf("fill BLDR_SHARED_INSTALL_CACHE = %q, want /cache/bldr-web-pkgs", got)
	}
	for _, m := range fill.GetMounts() {
		if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_CACHE && m.GetReadOnly() {
			t.Errorf("fill mount %s stayed ReadOnly=true", m.GetTarget())
		}
	}

	// Refuse nil spec or empty repository key.
	if err := AddPluginBuildMounts(nil, "projects/sample"); err == nil {
		t.Error("AddPluginBuildMounts accepted nil spec")
	}
	if err := AddPluginBuildMounts(spec.CloneVT(), ""); err == nil {
		t.Error("AddPluginBuildMounts accepted empty repo key")
	}
}

// TestClassifyOfflineError verifies that ClassifyOfflineError matches Go and
// Bun offline cache-miss failures with actionable devcache fill guidance while
// ignoring ordinary compile or syntax errors.
func TestClassifyOfflineError(t *testing.T) {
	// Verify positive offline dependency miss patterns.
	cases := []struct {
		// name identifies the failure case.
		name string
		// output is the simulated sandbox stderr/stdout.
		output string
		// wantSubstrings lists substrings required in the actionable error.
		wantSubstrings []string
	}{
		{
			name:   "go goproxy off",
			output: "go: downloading example.com/uncached-dep v1.2.3\nmain.go:3:8: module lookup disabled by GOPROXY=off\n",
			wantSubstrings: []string{
				"go dependency missing offline",
				"GOPROXY=off",
				"spacewave sandbox fill-cache",
				"projects/demo",
			},
		},
		{
			name:   "go missing go.sum entry",
			output: "main.go:3:8: missing go.sum entry for module providing package example.com/uncached-dep\n",
			wantSubstrings: []string{
				"go dependency missing offline",
				"missing go.sum entry",
				"fill-cache",
			},
		},
		{
			name:   "go network refusal under unshare-net",
			output: "go: downloading example.com/uncached-dep v1.2.3\ndial tcp: lookup proxy.golang.org: connection refused\n",
			wantSubstrings: []string{
				"go dependency missing offline",
				"proxy.golang.org",
				"fill-cache",
			},
		},
		{
			name:   "bun offline no cached manifest",
			output: "bun install v1.4.5\nerror: --offline: no cached manifest for \"nonexistent-dep\" (run once online, or use --prefer-offline)\n",
			wantSubstrings: []string{
				"bun dependency missing offline",
				"nonexistent-dep",
				"fill-cache",
			},
		},
		{
			name:   "bun offline frozen-lockfile not in cache",
			output: "error: --offline: \"@chainsafe/is-ip\" is not in the cache\n",
			wantSubstrings: []string{
				"bun dependency missing offline",
				"@chainsafe/is-ip",
				"fill-cache",
			},
		},
		{
			name:   "bun DNSResolveFailed under unshare-net",
			output: "bun install v1.4.5\nerror: DNSResolveFailed downloading package manifest missing-pkg\nerror: missing-pkg@1.0.0 failed to resolve\n",
			wantSubstrings: []string{
				"bun dependency missing offline",
				"DNSResolveFailed",
				"fill-cache",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ClassifyOfflineError(tc.output, "projects/demo")
			if err == nil {
				t.Fatalf("ClassifyOfflineError returned nil for %q", tc.output)
			}
			if !errors.Is(err, ErrOfflineDependencyMissing) {
				t.Fatalf("error %v does not wrap ErrOfflineDependencyMissing", err)
			}
			for _, sub := range tc.wantSubstrings {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("error %q missing substring %q", err.Error(), sub)
				}
			}
		})
	}

	// Verify ordinary build errors are not misclassified as devcache misses.
	for name, output := range map[string]string{
		"empty":         "",
		"go syntax":     "hello/hello.go:10:2: syntax error: unexpected newline",
		"ts type error": "error TS2304: Cannot find name 'unknownSymbol'.",
		"generic fail":  "sandbox build failed: exit status 1",
	} {
		if err := ClassifyOfflineError(output, "projects/demo"); err != nil {
			t.Errorf("negative case %s misclassified as %v", name, err)
		}
	}
}
