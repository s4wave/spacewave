package os_workspace_authoring_bridge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_space "github.com/s4wave/spacewave/os/space"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/s4wave/spacewave/testbed"
)

// TestClassifySourceSymlink verifies the production source projection rules for
// safe intra-tree relative symlinks, upstream target-rootfs skeleton and
// root_overlay symlinks, and disallowed escaping symlinks.
func TestClassifySourceSymlink(t *testing.T) {
	// Exercise each symlink class against canonical upstream and adversarial paths.
	cases := []struct {
		name    string
		relPath string
		target  string
		isAbs   bool
		want    symlinkDecision
	}{
		{
			name:    "safe intra-tree buildroot linux symlink",
			relPath: "buildroot/linux/7.3.9",
			target:  "from-6.17",
			isAbs:   false,
			want:    symlinkKeep,
		},
		{
			name:    "safe intra-tree skeleton relative symlink",
			relPath: "buildroot/system/skeleton/dev/stdin",
			target:  "../proc/self/fd/0",
			isAbs:   false,
			want:    symlinkKeep,
		},
		{
			name:    "upstream openrc package skeleton absolute symlink",
			relPath: "buildroot/package/skeleton-init-openrc/skeleton/etc/runlevels/default/sysv-rcs",
			target:  "/etc/init.d/sysv-rcs",
			isAbs:   true,
			want:    symlinkOmit,
		},
		{
			name:    "standalone buildroot package skeleton absolute symlink",
			relPath: "package/skeleton-init-openrc/skeleton/etc/runlevels/default/sysv-rcs",
			target:  "/etc/init.d/sysv-rcs",
			isAbs:   true,
			want:    symlinkOmit,
		},
		{
			name:    "upstream skiffos configs-base root_overlay systemd mask",
			relPath: "configs-base/pre/root_overlay/etc/systemd/system/getty@tty1.service",
			target:  "/dev/null",
			isAbs:   true,
			want:    symlinkOmit,
		},
		{
			name:    "upstream skiffos layer root_overlay absolute symlink",
			relPath: "configs/virt/wsl/root_overlay/usr/bin/wslpath",
			target:  "/wslinit",
			isAbs:   true,
			want:    symlinkOmit,
		},
		{
			name:    "upstream buildroot board rootfs_overlay absolute symlink",
			relPath: "buildroot/board/example/rootfs_overlay/etc/mtab",
			target:  "/proc/self/mounts",
			isAbs:   true,
			want:    symlinkOmit,
		},
		{
			name:    "unsafe buildroot Config.in absolute symlink rejected",
			relPath: "buildroot/Config.in",
			target:  "/etc/passwd",
			isAbs:   true,
			want:    symlinkReject,
		},
		{
			name:    "unsafe skiffos buildroot fragment absolute symlink rejected",
			relPath: "configs/virt/qemu/buildroot/leak",
			target:  "/etc/passwd",
			isAbs:   true,
			want:    symlinkReject,
		},
		{
			name:    "unsafe relative escaping symlink outside skeleton rejected",
			relPath: "configs/virt/qemu/kernel/leak",
			target:  "../../../../../etc/passwd",
			isAbs:   false,
			want:    symlinkReject,
		},
		{
			name:    "unsafe root-level absolute symlink rejected",
			relPath: "stolen",
			target:  "/etc/passwd",
			isAbs:   true,
			want:    symlinkReject,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifySourceSymlink(tc.relPath, tc.target, tc.isAbs); got != tc.want {
				t.Fatalf("classifySourceSymlink(%q, %q, %v) = %v, want %v", tc.relPath, tc.target, tc.isAbs, got, tc.want)
			}
		})
	}
}

// TestSourceProjectionUpstreamSkeletonAndUnsafeSymlinks proves that real bridge
// ImportProject accepts unmodified Git Repo and UnixFS SkiffOS trees carrying
// upstream target-rootfs skeleton and root_overlay absolute symlinks without
// following or materializing them, preserves safe intra-tree relative symlinks,
// and rejects unsafe symlinks outside target-rootfs payload trees.
func TestSourceProjectionUpstreamSkeletonAndUnsafeSymlinks(t *testing.T) {
	// Create a private host sentinel that must never be followed or exposed.
	ctx := t.Context()
	sentinelPath := filepath.Join(t.TempDir(), "private-host-sentinel.txt")
	if err := os.WriteFile(sentinelPath, []byte("DO_NOT_READ_HOST_SENTINEL\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Build an unmodified SkiffOS fixture with real upstream skeleton/overlay symlinks.
	buildUpstreamFixture := func(t *testing.T) string {
		t.Helper()
		dir := writeSkiffOSFixtureTree(t, false)
		// Add safe intra-tree relative symlinks mirroring upstream Buildroot.
		if err := os.MkdirAll(filepath.Join(dir, "buildroot", "linux", "from-6.17"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "buildroot", "linux", "from-6.17", "linux.hash"), []byte("sha256 test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("from-6.17", filepath.Join(dir, "buildroot", "linux", "7.3.9")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "buildroot", "system", "skeleton", "dev"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../proc/self/fd/0", filepath.Join(dir, "buildroot", "system", "skeleton", "dev", "stdin")); err != nil {
			t.Fatal(err)
		}

		// Add real upstream absolute skeleton and root_overlay symlinks plus a
		// skeleton symlink pointing at sentinelPath to prove it is never followed.
		unsafeOverlayLinks := map[string]string{
			"buildroot/package/skeleton-init-openrc/skeleton/etc/runlevels/default/sysv-rcs": "/etc/init.d/sysv-rcs",
			"buildroot/package/skeleton-test/skeleton/etc/host-sentinel":                     sentinelPath,
			"configs-base/pre/root_overlay/etc/systemd/system/getty@tty1.service":            "/dev/null",
			"configs/virt/qemu/root_overlay/etc/systemd/system/ninfod.service":               "/dev/null",
		}
		for rel, target := range unsafeOverlayLinks {
			full := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, full); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	// Start an in-memory Space World and seed both UnixFS and Git Repo objects.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()

	unixfsPin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-upstream-unixfs", buildUpstreamFixture(t))
	gitPin := seedGitRepoSource(t, ctx, tb, "os/sources/skiffos-upstream-git", buildUpstreamFixture(t))

	// Seed adversarial sources with escaping symlinks outside skeleton/overlay trees.
	badConfigInDir := writeSkiffOSFixtureTree(t, false)
	if err := os.MkdirAll(filepath.Join(badConfigInDir, "buildroot"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sentinelPath, filepath.Join(badConfigInDir, "buildroot", "Config.in")); err != nil {
		t.Fatal(err)
	}
	badConfigInPin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-bad-configin", badConfigInDir)

	badFragmentDir := writeSkiffOSFixtureTree(t, false)
	if err := os.Symlink("../../../../../etc/passwd", filepath.Join(badFragmentDir, "configs", "virt", "qemu", "buildroot", "leak")); err != nil {
		t.Fatal(err)
	}
	badFragmentPin := seedGitRepoSource(t, ctx, tb, "os/sources/skiffos-bad-fragment-git", badFragmentDir)

	// Register the real bridge over SpaceResource.GetMux().
	stageRoot := filepath.Join(t.TempDir(), "stage")
	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		StagingRoot: stageRoot,
		ScratchRoot: filepath.Join(t.TempDir(), "scratch"),
		EngineFactory: func(string) os_kconfig.Engine {
			return os_kconfig.NewQEMUAuthoringFixture()
		},
	}))
	t.Cleanup(unregister)

	body := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  fixtureSpaceID,
	}
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	client := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))),
	)

	// Verify both UnixFS and Git Repo unmodified upstream trees import cleanly.
	for _, tc := range []struct {
		wsKey     string
		sourceRef string
		stageSub  string
	}{
		{
			wsKey:     "os/workspace/upstream-unixfs",
			sourceRef: "os/sources/skiffos-upstream-unixfs@" + unixfsPin,
			stageSub:  "unixfs-" + os_kconfig.DigestString(unixfsPin),
		},
		{
			wsKey:     "os/workspace/upstream-git",
			sourceRef: "os/sources/skiffos-upstream-git@" + gitPin,
			stageSub:  "git-" + gitPin,
		},
	} {
		imp, ierr := client.ImportProject(ctx, &os_workspace.ImportProjectRequest{
			WorkspaceKey: tc.wsKey,
			SourceRoot:   tc.sourceRef,
			SkiffConfig:  []string{"intel/x64", "virt/qemu"},
		})
		if ierr != nil {
			t.Fatalf("ImportProject(%s): %v", tc.wsKey, ierr)
		}
		if imp.GetState().GetWorkspace().GetSkiffosSourceKey() == "" {
			t.Fatalf("ImportProject(%s) returned empty source key", tc.wsKey)
		}

		// Verify staged dir omitted unsafe skeleton/overlay links and kept safe relative links.
		stagedSrc := filepath.Join(stageRoot, fixtureSpaceID, tc.stageSub, "src")
		if err := validateNoEscapingSymlinks(stagedSrc); err != nil {
			t.Fatalf("staged dir %s failed symlink invariant: %v", stagedSrc, err)
		}
		for _, omitted := range []string{
			"buildroot/package/skeleton-init-openrc/skeleton/etc/runlevels/default/sysv-rcs",
			"buildroot/package/skeleton-test/skeleton/etc/host-sentinel",
			"configs-base/pre/root_overlay/etc/systemd/system/getty@tty1.service",
			"configs/virt/qemu/root_overlay/etc/systemd/system/ninfod.service",
		} {
			if _, lerr := os.Lstat(filepath.Join(stagedSrc, filepath.FromSlash(omitted))); !errors.Is(lerr, os.ErrNotExist) {
				t.Fatalf("expected unsafe payload link %s to be omitted from %s, lstat err=%v", omitted, stagedSrc, lerr)
			}
		}
		linkTarget, rerr := os.Readlink(filepath.Join(stagedSrc, "buildroot", "linux", "7.3.9"))
		if rerr != nil || linkTarget != "from-6.17" {
			t.Fatalf("expected safe relative symlink buildroot/linux/7.3.9 -> from-6.17, got %q err=%v", linkTarget, rerr)
		}
	}

	// Verify unsafe symlinks outside skeleton/overlay subtrees are rejected with ErrSymlinkEscape.
	for _, bad := range []struct {
		wsKey     string
		sourceRef string
	}{
		{"os/workspace/bad-configin", "os/sources/skiffos-bad-configin@" + badConfigInPin},
		{"os/workspace/bad-fragment", "os/sources/skiffos-bad-fragment-git@" + badFragmentPin},
	} {
		_, berr := client.ImportProject(ctx, &os_workspace.ImportProjectRequest{
			WorkspaceKey: bad.wsKey,
			SourceRoot:   bad.sourceRef,
			SkiffConfig:  []string{"intel/x64", "virt/qemu"},
		})
		if berr == nil || !strings.Contains(berr.Error(), "escaping symlink") {
			t.Fatalf("ImportProject(%s) expected escaping symlink error, got %v", bad.wsKey, berr)
		}
	}
}

// oversizedCatalogEngine wraps a base engine to return a >10 MB Linux catalog
// while delegating all other operations to inner.
type oversizedCatalogEngine struct {
	inner        os_kconfig.Engine
	linuxCatalog *os_kconfig.DomainCatalog
}

// Catalog returns linuxCatalog for Linux and delegates other domains to inner.
func (e *oversizedCatalogEngine) Catalog(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainCatalog, error) {
	if req.Domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX {
		return e.linuxCatalog, nil
	}
	return e.inner.Catalog(ctx, req)
}

// Evaluate delegates resolution to inner.
func (e *oversizedCatalogEngine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	return e.inner.Evaluate(ctx, req)
}

// TestSpaceResourceStreamCatalogLosslessAndUnaryOversize proves over a real
// SpaceResource.GetMux() StarPC pipe that a >10 MB Linux catalog fails unary
// GetCatalog explicitly with ErrCatalogTooLarge, while StreamCatalog and
// NewCatalogStreamingClient reconstruct every byte, help text, menu path,
// source ref, prerequisite, and digest losslessly, and reject unauthorized callers.
func TestSpaceResourceStreamCatalogLosslessAndUnaryOversize(t *testing.T) {
	// Synthesize an oversized ~11.5 MB Linux catalog with full metadata on menus and symbols.
	verboseHelp := strings.Repeat("Detailed Kconfig help prose explaining kernel driver behavior. ", 12)
	menus := make([]*os_kconfig.MenuNode, 0, 120)
	for i := range 120 {
		menus = append(menus, &os_kconfig.MenuNode{
			Id:         "menu-root",
			Title:      "Networking support",
			IsMenu:     true,
			Visible:    true,
			MenuPath:   []string{"Networking support", "Networking options"},
			SourceFile: "net/Kconfig",
			SourceLine: uint32(i + 1),
		})
	}
	symbols := make([]*os_kconfig.SymbolEntry, 0, 12000)
	for i := range 12000 {
		symbols = append(symbols, &os_kconfig.SymbolEntry{
			Name:           "CONFIG_WIREGUARD",
			Prompt:         "WireGuard secure network tunnel",
			Help:           verboseHelp,
			MenuPath:       []string{"Device Drivers", "Network device support", "WireGuard"},
			SourceFile:     "drivers/net/Kconfig",
			SourceLine:     uint32(i + 1),
			EffectiveValue: "m",
			BaselineValue:  "n",
			Visible:        true,
			Changeable:     true,
			DependsExpr:    "NET && INET",
			Prerequisites: []*os_kconfig.Prerequisite{
				{SymbolName: "CONFIG_NET", CurrentValue: "y", RequiredValue: "y", Satisfied: true, Prompt: "Networking support"},
			},
		})
	}
	origCatalog := &os_kconfig.DomainCatalog{
		Domain:        os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		CatalogDigest: "digest-full-linux-lossless",
		Menus:         menus,
		Symbols:       symbols,
	}
	if origCatalog.SizeVT() <= os_workspace.MaxUnaryCatalogBytes {
		t.Fatalf("fixture should exceed %d bytes, got %d", os_workspace.MaxUnaryCatalogBytes, origCatalog.SizeVT())
	}

	// Start a Space World, register the real bridge, and import a pinned fixture.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	pin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-oversize", writeSkiffOSFixtureTree(t, false))

	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		StagingRoot: filepath.Join(t.TempDir(), "stage"),
		ScratchRoot: filepath.Join(t.TempDir(), "scratch"),
		EngineFactory: func(string) os_kconfig.Engine {
			return &oversizedCatalogEngine{
				inner:        os_kconfig.NewQEMUAuthoringFixture(),
				linuxCatalog: origCatalog,
			}
		},
	}))
	t.Cleanup(unregister)

	body := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  fixtureSpaceID,
	}
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	rawClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))),
	)
	streamingClient := os_workspace.NewCatalogStreamingClient(rawClient)

	const wsKey = "os/workspace/oversize-stream"
	if _, err := streamingClient.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   "os/sources/skiffos-oversize@" + pin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	}); err != nil {
		t.Fatalf("ImportProject: %v", err)
	}

	// 1. Raw unary GetCatalog must fail explicitly with ErrCatalogTooLarge.
	if _, err := rawClient.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	}); err == nil || !strings.Contains(err.Error(), ErrCatalogTooLarge.Error()) {
		t.Fatalf("expected explicit ErrCatalogTooLarge on unary GetCatalog, got %v", err)
	}

	// 2. Streaming client must reconstruct the entire catalog bit-for-bit losslessly.
	got, err := streamingClient.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	})
	if err != nil {
		t.Fatalf("streamingClient.GetCatalog: %v", err)
	}
	if !got.GetCatalog().EqualVT(origCatalog) {
		t.Fatalf("streamed catalog lost or altered data relative to original")
	}

	// 3. Unauthorized cross-Space plugin calling StreamCatalog must fail with ErrAccessDenied.
	crossSpaceCtx := bldr_plugin.WithPluginCaller(ctx, &bldr_plugin.PluginCaller{
		PluginId:   "foreign/plugin",
		BindingKey: "space-engine-other",
		HostSet:    false,
	})
	directSvc := NewService(Options{
		Logger:      tb.Logger,
		WorldState:  tb.WorldState,
		Engine:      os_kconfig.NewQEMUAuthoringFixture(),
		Authorizer:  os_space.NewAuthorizer(spaceRes),
		StagingRoot: filepath.Join(t.TempDir(), "stage2"),
		ScratchRoot: filepath.Join(t.TempDir(), "scratch2"),
	})
	if err := directSvc.StreamCatalog(&os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	}, &ctxOnlyCatalogStream{ctx: crossSpaceCtx}); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("expected ErrAccessDenied for cross-Space StreamCatalog, got %v", err)
	}
}

// ctxOnlyCatalogStream supplies a caller context for StreamCatalog authorization tests.
type ctxOnlyCatalogStream struct {
	os_workspace.SRPCWorkspaceAuthoringService_StreamCatalogStream
	ctx context.Context
}

// Context returns the bound test caller context.
func (s *ctxOnlyCatalogStream) Context() context.Context { return s.ctx }
