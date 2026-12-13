//go:build !js

package resource_testbed

import (
	"context"
	"testing"

	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/sirupsen/logrus"
)

// TestResourceTestbedDefaultLoggerLevel verifies the resource testbed defaults
// to warn level (or debug under go test -v) when SPACEWAVE_TEST_LOG_LEVEL is unset.
func TestResourceTestbedDefaultLoggerLevel(t *testing.T) {
	// Clear any ambient log-level override so default resolution applies.
	t.Setenv(world_testbed.TestLogLevelEnvVar, "")

	// Determine the expected level for the current testing.Verbose() mode.
	want := logrus.WarnLevel
	if testing.Verbose() {
		want = logrus.DebugLevel
	}

	// Construct the resource testbed and verify its World testbed logger level.
	ctx := context.Background()
	tb, _, cleanup := SetupTestbedWithClient(ctx, t)
	defer cleanup()
	if got := tb.Logger.Logger.GetLevel(); got != want {
		t.Fatalf("SetupTestbedWithClient() logger level = %v, want %v", got, want)
	}

	// Verify fallback logger helpers also resolve to the default level.
	if got := resolveTestbedLogger(nil).Logger.GetLevel(); got != want {
		t.Fatalf("resolveTestbedLogger(nil) level = %v, want %v", got, want)
	}
	srv := NewTestbedResourceServer(ctx, nil, tb.Bus, tb.Volume.GetID(), tb.BucketId)
	if got := srv.le.Logger.GetLevel(); got != want {
		t.Fatalf("NewTestbedResourceServer(nil) level = %v, want %v", got, want)
	}
}

// TestResourceTestbedLoggerEnvOverride verifies SPACEWAVE_TEST_LOG_LEVEL
// overrides the resource testbed's default logger level.
func TestResourceTestbedLoggerEnvOverride(t *testing.T) {
	// Override the default level via SPACEWAVE_TEST_LOG_LEVEL.
	t.Setenv(world_testbed.TestLogLevelEnvVar, "info")

	// Construct the resource testbed and verify the override takes effect.
	ctx := context.Background()
	tb, _, cleanup := SetupTestbedWithClient(ctx, t)
	defer cleanup()
	if got := tb.Logger.Logger.GetLevel(); got != logrus.InfoLevel {
		t.Fatalf("SetupTestbedWithClient() logger level = %v, want %v", got, logrus.InfoLevel)
	}

	// Verify nil-logger fallback helpers also honor SPACEWAVE_TEST_LOG_LEVEL.
	if got := resolveTestbedLogger(nil).Logger.GetLevel(); got != logrus.InfoLevel {
		t.Fatalf("resolveTestbedLogger(nil) level = %v, want %v", got, logrus.InfoLevel)
	}
	srv := NewTestbedResourceServer(ctx, nil, tb.Bus, tb.Volume.GetID(), tb.BucketId)
	if got := srv.le.Logger.GetLevel(); got != logrus.InfoLevel {
		t.Fatalf("NewTestbedResourceServer(nil) level = %v, want %v", got, logrus.InfoLevel)
	}
}

// TestResourceTestbedPreservesExplicitLogger verifies caller-provided loggers
// are preserved untouched across resource testbed helpers.
func TestResourceTestbedPreservesExplicitLogger(t *testing.T) {
	// Set a conflicting environment override to ensure explicit callers win.
	t.Setenv(world_testbed.TestLogLevelEnvVar, "error")

	// Build a caller-owned logger at info level with a distinguishing field.
	customLog := logrus.New()
	customLog.SetLevel(logrus.InfoLevel)
	customEntry := logrus.NewEntry(customLog).WithField("caller", "explicit")

	// Pass the explicit logger through SetupTestbedWithClient.
	ctx := context.Background()
	tb, _, cleanup := SetupTestbedWithClient(ctx, t, world_testbed.WithLogger(customEntry))
	defer cleanup()
	if tb.Logger != customEntry {
		t.Fatal("SetupTestbedWithClient(WithLogger) did not preserve the caller logger")
	}
	if got := tb.Logger.Logger.GetLevel(); got != logrus.InfoLevel {
		t.Fatalf("SetupTestbedWithClient(WithLogger) mutated level to %v, want %v", got, logrus.InfoLevel)
	}

	// Verify resolveTestbedLogger and NewTestbedResourceServer keep the caller entry.
	if got := resolveTestbedLogger(tb); got != customEntry {
		t.Fatal("resolveTestbedLogger(tb) did not return tb.Logger")
	}
	srv := NewTestbedResourceServer(ctx, customEntry, tb.Bus, tb.Volume.GetID(), tb.BucketId)
	if srv.le != customEntry {
		t.Fatal("NewTestbedResourceServer did not preserve the caller logger")
	}
	if got := srv.le.Logger.GetLevel(); got != logrus.InfoLevel {
		t.Fatalf("NewTestbedResourceServer mutated level to %v, want %v", got, logrus.InfoLevel)
	}
}
