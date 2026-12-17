//go:build !js

package bldr_manifest_builder_controller

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	"github.com/s4wave/spacewave/bldr/testbed"
	"github.com/sirupsen/logrus"
)

// TestValidateStartupFilesParallelDeterministicError verifies that parallel
// SHA-256 validation accepts unchanged trees and reports the first mismatched
// file in manifest order even when multiple files fail concurrently.
func TestValidateStartupFilesParallelDeterministicError(t *testing.T) {
	// Write 32 fixture files and capture their SHA-256 identities.
	tmpDir := t.TempDir()
	paths := make([]string, 32)
	for i := range paths {
		rel := "file-" + strconv.Itoa(i) + ".go"
		paths[i] = rel
		writeSettledFile(t, filepath.Join(tmpDir, rel), "package p\n// "+rel+"\n")
	}
	inputManifest := bldr_manifest_builder.NewInputManifest(paths, nil)
	if err := captureFileIdentities(tmpDir, inputManifest); err != nil {
		t.Fatal(err)
	}
	if err := validateStartupFiles(tmpDir, inputManifest); err != nil {
		t.Fatalf("expected clean parallel validation, got: %v", err)
	}

	// Corrupt two files at indices 5 and 20 and require deterministic reporting of index 5.
	for _, idx := range []int{5, 20} {
		if err := os.WriteFile(filepath.Join(tmpDir, paths[idx]), []byte("package p\n// changed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	err := validateStartupFiles(tmpDir, inputManifest)
	if err == nil {
		t.Fatal("expected mismatch error after corrupting files")
	}
	if !strings.Contains(err.Error(), paths[5]) {
		t.Fatalf("error = %q, want earliest mismatched file %q", err.Error(), paths[5])
	}
}

// TestStartupCacheHitRebuildsWhenEditedBeforeRuntimeRead verifies that an input
// file edited right after startup validation triggers a rebuild on a watching
// builder, whether the edit lands before or after SourceWatcher.SetPaths.
func TestStartupCacheHitRebuildsWhenEditedBeforeRuntimeRead(t *testing.T) {
	// Set up a settled input file and an in-memory world holding a cached manifest.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tmpDir := t.TempDir()
	mainPath := filepath.Join(tmpDir, "main.go")
	writeSettledFile(t, mainPath, "package main\n// v1\n")

	rootLogger := logrus.New()
	rootLogger.SetLevel(logrus.DebugLevel)
	tb, err := testbed.BuildTestbed(ctx, logrus.NewEntry(rootLogger))
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Build a startup cache result backed by the settled input file.
	meta := bldr_manifest.NewManifestMeta("demo", bldr_manifest.BuildType_DEV, "desktop/linux/amd64", 1)
	builderConfig := &bldr_manifest_builder.BuilderConfig{
		ManifestMeta: meta,
		SourcePath:   tmpDir,
		WorkingPath:  t.TempDir(),
	}
	builderControllerConfig := newTestBuilderControllerProto(t)
	startupResult := buildStartupBuilderResult(t, tmpDir, builderControllerConfig)
	cachedRef := startupResult.GetManifestRef().GetManifestRef()

	// Start the watching builder controller with the cached startup result.
	testStartupCacheBuilderState.cacheSafe.Store(true)
	testStartupCacheBuilderState.buildCalls.Store(0)
	testStartupCacheBuilderState.buildSubManifest.Store(false)
	testStartupCacheBuilderState.failBuild.Store(false)
	tb.AddFactory(newTestStartupCacheBuilderFactory(tb.GetBus()))

	controllerConfig := NewConfig(
		builderConfig,
		builderControllerConfig,
		nil,
		true,
		startupResult,
	)
	ctrl := NewController(tb.GetLogger(), tb.GetBus(), controllerConfig)
	errCh := make(chan error, 1)
	go func() {
		errCh <- ctrl.Execute(ctx)
	}()

	// Await the startup-validated cached result (zero compiles so far).
	firstResult, err := ctrl.GetResultPromise().Await(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !firstResult.GetManifestRef().GetManifestRef().EqualVT(cachedRef) {
		t.Fatalf("first result ref = %v, want cached ref %v", firstResult.GetManifestRef().GetManifestRef(), cachedRef)
	}
	if calls := testStartupCacheBuilderState.buildCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 builds on startup cache hit, got %d", calls)
	}

	// Edit main.go immediately after startup validation (without waiting for
	// watch setup to settle), simulating an edit between preflight and runtime.
	firstPromise, waitCh := ctrl.GetResultPromise().GetPromise()
	if firstPromise == nil {
		t.Fatal("expected active result promise")
	}
	if err := os.WriteFile(mainPath, []byte("package main\n// v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Require the builder to notice the edit, rebuild, and publish the new result.
	for {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for rebuild after edit (buildCalls=%d)", testStartupCacheBuilderState.buildCalls.Load())
		case <-waitCh:
		}
		var nextPromise *bldr_manifest_builder.BuilderResult
		p, nextWait := ctrl.GetResultPromise().GetPromise()
		waitCh = nextWait
		if p == firstPromise || p == nil {
			continue
		}
		nextPromise, err = p.Await(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if nextPromise.GetManifestRef().GetManifestRef().GetBucketId() == "built-bucket" {
			break
		}
	}
	if calls := testStartupCacheBuilderState.buildCalls.Load(); calls < 1 {
		t.Fatalf("expected rebuild after edit, got buildCalls=%d", calls)
	}

	// Cancel and verify clean controller exit.
	cancel()
	if execErr := <-errCh; execErr != nil && !strings.Contains(execErr.Error(), "context canceled") {
		t.Fatalf("controller exit err: %v", execErr)
	}
}
