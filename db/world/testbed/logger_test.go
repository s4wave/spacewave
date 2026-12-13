package testbed

import (
	"context"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestResolveTestLogLevel verifies the precedence between SPACEWAVE_TEST_LOG_LEVEL,
// testing.Verbose(), and the quiet warn default.
func TestResolveTestLogLevel(t *testing.T) {
	// Exercise each combination of environment override and verbose flag.
	cases := []struct {
		name    string
		env     string
		verbose bool
		want    logrus.Level
	}{
		{name: "quiet default", env: "", verbose: false, want: logrus.WarnLevel},
		{name: "verbose default", env: "", verbose: true, want: logrus.DebugLevel},
		{name: "env debug", env: "debug", verbose: false, want: logrus.DebugLevel},
		{name: "env info", env: "info", verbose: false, want: logrus.InfoLevel},
		{name: "env warn overrides verbose", env: "warn", verbose: true, want: logrus.WarnLevel},
		{name: "env error overrides verbose", env: "error", verbose: true, want: logrus.ErrorLevel},
		{name: "env trimmed uppercase", env: "  INFO  ", verbose: false, want: logrus.InfoLevel},
		{name: "invalid env falls back to warn", env: "bogus", verbose: false, want: logrus.WarnLevel},
		{name: "invalid env falls back to verbose debug", env: "bogus", verbose: true, want: logrus.DebugLevel},
	}

	// Verify each table case resolves to the expected logrus level.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveTestLogLevel(tc.env, tc.verbose)
			if got != tc.want {
				t.Fatalf("resolveTestLogLevel(%q, %v) = %v, want %v", tc.env, tc.verbose, got, tc.want)
			}
		})
	}
}

// TestDefaultLoggerLevel verifies Default uses warn by default and debug under -v.
func TestDefaultLoggerLevel(t *testing.T) {
	// Clear any ambient override so the default policy governs the logger.
	t.Setenv(TestLogLevelEnvVar, "")

	// Construct the default World testbed and schedule cleanup.
	tb, err := Default(context.Background())
	if err != nil {
		t.Fatalf("Default() error: %v", err)
	}
	defer tb.Release()

	// Compare the testbed logger level against the active testing.Verbose() mode.
	want := logrus.WarnLevel
	if testing.Verbose() {
		want = logrus.DebugLevel
	}
	if got := tb.Logger.Logger.GetLevel(); got != want {
		t.Fatalf("Default() logger level = %v, want %v", got, want)
	}
}

// TestDefaultLoggerEnvOverride verifies SPACEWAVE_TEST_LOG_LEVEL overrides the default.
func TestDefaultLoggerEnvOverride(t *testing.T) {
	// Check every supported log level via NewDefaultLogger.
	for _, tc := range []struct {
		env  string
		want logrus.Level
	}{
		{env: "debug", want: logrus.DebugLevel},
		{env: "info", want: logrus.InfoLevel},
		{env: "warn", want: logrus.WarnLevel},
		{env: "error", want: logrus.ErrorLevel},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv(TestLogLevelEnvVar, tc.env)
			if got := NewDefaultLogger().Logger.GetLevel(); got != tc.want {
				t.Fatalf("NewDefaultLogger() level = %v, want %v", got, tc.want)
			}
		})
	}

	// Verify Default propagates the environment override onto the constructed testbed.
	t.Setenv(TestLogLevelEnvVar, "info")
	tb, err := Default(context.Background())
	if err != nil {
		t.Fatalf("Default() error: %v", err)
	}
	defer tb.Release()
	if got := tb.Logger.Logger.GetLevel(); got != logrus.InfoLevel {
		t.Fatalf("Default() logger level with env=info = %v, want %v", got, logrus.InfoLevel)
	}
}

// TestWithLoggerPreservesExplicitLogger verifies an explicit caller logger is
// kept unchanged even when SPACEWAVE_TEST_LOG_LEVEL is set.
func TestWithLoggerPreservesExplicitLogger(t *testing.T) {
	// Set a conflicting environment level to ensure explicit callers win.
	t.Setenv(TestLogLevelEnvVar, "error")

	// Build a caller-owned logger at info level with a distinguishing field.
	customLog := logrus.New()
	customLog.SetLevel(logrus.InfoLevel)
	customEntry := logrus.NewEntry(customLog).WithField("caller", "explicit")

	// Verify Default preserves the caller entry and its level.
	tb, err := Default(context.Background(), WithLogger(customEntry))
	if err != nil {
		t.Fatalf("Default(WithLogger) error: %v", err)
	}
	defer tb.Release()
	if tb.Logger != customEntry {
		t.Fatal("Default(WithLogger) did not preserve the caller logger entry")
	}
	if got := tb.Logger.Logger.GetLevel(); got != logrus.InfoLevel {
		t.Fatalf("Default(WithLogger) mutated logger level to %v, want %v", got, logrus.InfoLevel)
	}

	// Verify WithTestbedOptions also preserves the caller entry and its level.
	tb2, err := WithTestbedOptions(context.Background(), nil, []Option{WithLogger(customEntry)})
	if err != nil {
		t.Fatalf("WithTestbedOptions(WithLogger) error: %v", err)
	}
	defer tb2.Release()
	if tb2.Logger != customEntry {
		t.Fatal("WithTestbedOptions(WithLogger) did not preserve the caller logger entry")
	}
	if got := tb2.Logger.Logger.GetLevel(); got != logrus.InfoLevel {
		t.Fatalf("WithTestbedOptions(WithLogger) mutated logger level to %v, want %v", got, logrus.InfoLevel)
	}
}
