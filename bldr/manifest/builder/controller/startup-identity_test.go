package bldr_manifest_builder_controller

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	"github.com/s4wave/spacewave/bldr/testbed"
	"github.com/sirupsen/logrus"
)

// TestStartupCacheRejectsDifferentBuildIdentity prevents cached development or
// cross-platform output from satisfying a different requested build.
func TestStartupCacheRejectsDifferentBuildIdentity(t *testing.T) {
	for _, field := range []string{"manifest", "build", "platform"} {
		t.Run(field, func(t *testing.T) {
			// Create valid cached input whose only mismatch is its build identity.
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, "main.go"), []byte("package main\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cached := buildStartupBuilderResult(t, directory, newTestBuilderControllerProto(t))
			meta := cached.GetManifest().GetMeta()
			switch field {
			case "manifest":
				meta.ManifestId = "another-plugin"
			case "build":
				meta.BuildType = bldr_manifest.BuildType_RELEASE.String()
			case "platform":
				meta.PlatformId = "desktop/windows/amd64"
			}
			cached.ManifestRef.Meta = meta.CloneVT()

			// A mismatched cached result must run the compiler for the requested target.
			result, builds := runStartupExecuteTest(t, directory, cached, true)
			if builds != 1 {
				t.Fatalf("compiler calls = %d, want 1", builds)
			}
			want := bldr_manifest.NewManifestMeta("demo", bldr_manifest.BuildType_DEV, "desktop/linux/amd64", 1)
			if !result.GetManifest().GetMeta().EqualVT(want) {
				t.Fatal("compiler did not return the requested build identity")
			}
		})
	}
}

// TestStartupCacheRejectsDifferentDeclaration changes what the project declares
// about a manifest beside its sources. The manifest records it, so a cached one
// must not stand in for the new declaration.
func TestStartupCacheRejectsDifferentDeclaration(t *testing.T) {
	// Validate a cached result against the declaration it was built from.
	directory := t.TempDir()
	writeSettledFile(t, filepath.Join(directory, "main.go"), "package main\n")
	builder := newTestBuilderControllerProto(t)
	validate := func(change func(*bldr_manifest_builder.BuilderConfig)) string {
		t.Helper()
		cached := buildStartupBuilderResult(t, directory, builder)
		conf := &bldr_manifest_builder.BuilderConfig{
			ManifestMeta: cached.GetManifest().GetMeta().CloneVT(),
			SourcePath:   directory,
		}
		conf.ManifestMeta.Rev++
		cached.Manifest.Deps = []string{"provider"}
		conf.Deps = []string{"provider"}
		change(conf)
		ctrl := NewController(logrus.NewEntry(logrus.New()), nil, NewConfig(conf, builder, nil, false, cached))
		result, err := ctrl.validateStartupBuilderResult(t.Context(), ctrl.le, &testStartupCacheBuilder{})
		if err != nil {
			t.Fatal(err)
		}
		return result.reason
	}
	testStartupCacheBuilderState.cacheSafe.Store(true)
	if reason := validate(func(*bldr_manifest_builder.BuilderConfig) {}); reason != "" {
		t.Fatalf("rejected its own declaration: %s", reason)
	}

	// Change each part.
	for name, change := range map[string]func(*bldr_manifest_builder.BuilderConfig){
		"deps":         func(c *bldr_manifest_builder.BuilderConfig) { c.Deps = []string{"other"} },
		"web packages": func(c *bldr_manifest_builder.BuilderConfig) { c.WebPkgs = []*bldr_manifest.WebPkgAssets{{Path: "p"}} },
		"description":  func(c *bldr_manifest_builder.BuilderConfig) { c.ManifestMeta.Description = "new" },
		"background":   func(c *bldr_manifest_builder.BuilderConfig) { c.ManifestMeta.Background = true },
		"node types":   func(c *bldr_manifest_builder.BuilderConfig) { c.ManifestMeta.NodeTypeIds = []string{"new"} },
		"op types":     func(c *bldr_manifest_builder.BuilderConfig) { c.ManifestMeta.OpTypeIds = []string{"new"} },
	} {
		if validate(change) == "" {
			t.Errorf("reused the cached manifest after the %s changed", name)
		}
	}
}

// TestStartupCacheReusesPlatformIndependentOutput reuses the output of a bundler,
// which it commits for no platform, in a build for one.
func TestStartupCacheReusesPlatformIndependentOutput(t *testing.T) {
	directory := t.TempDir()
	writeSettledFile(t, filepath.Join(directory, "main.go"), "package main\n")
	cached := buildStartupBuilderResult(t, directory, newTestBuilderControllerProto(t))
	cached.GetManifest().GetMeta().PlatformId = bldr_platform.NewNonePlatform().GetPlatformID()
	cached.ManifestRef.Meta = cached.GetManifest().GetMeta().CloneVT()
	if _, builds := runStartupExecuteTest(t, directory, cached, true); builds != 0 {
		t.Fatalf("compiler calls = %d, want 0", builds)
	}
}

// TestStartupCacheFindsWorldVolume validates a stored result in a World whose
// volume has nothing to do with the peer that signs the transactions.
func TestStartupCacheFindsWorldVolume(t *testing.T) {
	// Store a result in an in-memory volume.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.BuildTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	directory := t.TempDir()
	writeSettledFile(t, filepath.Join(directory, "main.go"), "package main\n")
	builder := newTestBuilderControllerProto(t)
	cached := buildStoredStartupBuilderResult(t, tb, directory, builder)

	// Validate it for a builder that signs, as every configured builder does.
	conf := &bldr_manifest_builder.BuilderConfig{
		ManifestMeta: cached.GetManifest().GetMeta(),
		SourcePath:   directory,
		EngineId:     tb.GetWorldEngineID(),
		PeerId:       tb.GetVolume().GetPeerID().String(),
	}
	ctrl := NewController(le, tb.GetBus(), NewConfig(conf, builder, nil, false, cached))
	reason, err := ctrl.validateStartupManifestAvailability(ctx, le, cached)
	if err != nil || reason != "" {
		t.Fatalf("rejected a stored manifest: %q, %v", reason, err)
	}
}
