package bldr_platform_go

import (
	"errors"
	"testing"
)

func TestPlatformToGoEnvNilPlatformReturnsError(t *testing.T) {
	t.Parallel()

	// Nil platform must return ErrUnsupportedPlatform instead of panicking.
	if _, err := PlatformToGoEnv(nil); !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatalf("PlatformToGoEnv(nil) err = %v, want ErrUnsupportedPlatform", err)
	}
}
