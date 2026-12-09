//go:build !js

package spacewave_cli

import (
	"testing"
	"time"
)

// TestGetStatusMountSessionTimeoutDefault checks that an unset override uses
// the default 10-second mount timeout.
func TestGetStatusMountSessionTimeoutDefault(t *testing.T) {
	// Clear the override and read the configured timeout.
	t.Setenv(statusMountSessionTimeoutEnvVar, "")
	got, err := getStatusMountSessionTimeout()
	if err != nil {
		t.Fatalf("get timeout: %v", err)
	}
	if got != 10*time.Second {
		t.Fatalf("timeout = %s, want 10s", got)
	}
}

// TestGetStatusMountSessionTimeoutOverride checks that a valid duration env
// var overrides the default mount timeout.
func TestGetStatusMountSessionTimeoutOverride(t *testing.T) {
	// Set an explicit duration override and read the configured timeout.
	t.Setenv(statusMountSessionTimeoutEnvVar, "2ms")
	got, err := getStatusMountSessionTimeout()
	if err != nil {
		t.Fatalf("get timeout: %v", err)
	}
	if got != 2*time.Millisecond {
		t.Fatalf("timeout = %s, want 2ms", got)
	}
}

func TestGetStatusMountSessionTimeoutInvalid(t *testing.T) {
	t.Setenv(statusMountSessionTimeoutEnvVar, "nope")
	if _, err := getStatusMountSessionTimeout(); err == nil {
		t.Fatal("expected invalid timeout error")
	}
}
