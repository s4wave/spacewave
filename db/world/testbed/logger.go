package testbed

import (
	"os"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestLogLevelEnvVar names the environment variable that overrides the default
// testbed logger level (for example "debug", "info", "warn", or "error").
const TestLogLevelEnvVar = "SPACEWAVE_TEST_LOG_LEVEL"

// DefaultLogLevel returns the log level used when constructing a default
// testbed logger. It prefers SPACEWAVE_TEST_LOG_LEVEL when set to a valid
// level, falls back to debug when go test is invoked with -v, and defaults to
// warn otherwise.
func DefaultLogLevel() logrus.Level {
	return resolveTestLogLevel(os.Getenv(TestLogLevelEnvVar), isTestingVerbose())
}

// NewDefaultLogger constructs a logrus entry configured with DefaultLogLevel.
func NewDefaultLogger() *logrus.Entry {
	// Configure a fresh logger at the resolved testbed log level.
	log := logrus.New()
	log.SetLevel(DefaultLogLevel())
	return logrus.NewEntry(log)
}

// isTestingVerbose reports whether the current process is running under go test
// with verbose output enabled.
func isTestingVerbose() bool {
	return testing.Testing() && testing.Verbose()
}

// resolveTestLogLevel picks the log level from an explicit environment override,
// verbose test mode, or the quiet warn default.
func resolveTestLogLevel(envValue string, verbose bool) logrus.Level {
	// Honor an explicit SPACEWAVE_TEST_LOG_LEVEL override when valid.
	if raw := strings.TrimSpace(envValue); raw != "" {
		if level, err := logrus.ParseLevel(strings.ToLower(raw)); err == nil {
			return level
		}
	}

	// Preserve verbose test output when go test -v is active.
	if verbose {
		return logrus.DebugLevel
	}

	return logrus.WarnLevel
}
