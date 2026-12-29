package bldr_platform_go

import (
	"errors"
	"slices"
	"testing"

	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
)

func TestTinyGoTarget(t *testing.T) {
	testCases := []struct {
		platformID     string
		expectedTarget string
		expectError    bool
	}{
		{"desktop/wasi/wasm", "wasm-unknown", false},
		{"web/wasi/wasm", "wasm-unknown", false},
		{"web/js/wasm", "", true},
		{"desktop/linux/amd64", "", true},
		{"js", "", true},
		{"cloudflare-workers", "", true},
	}

	for _, tc := range testCases {
		t.Run(tc.platformID, func(t *testing.T) {
			// Parse the platform under test.
			plat, err := bldr_platform.ParsePlatform(tc.platformID)
			if err != nil {
				t.Fatalf("%s: unexpected error: %s", tc.platformID, err.Error())
				return
			}

			// Convert to a TinyGo target and check the result.
			target, err := PlatformToTinyGoTarget(plat)
			if tc.expectError {
				if err == nil {
					t.Fatalf("%s: expected error but got none", tc.platformID)
				}
				if !errors.Is(err, ErrTinyGoUnsupported) {
					t.Fatalf("%s: expected ErrTinyGoUnsupported, got %v", tc.platformID, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s: unexpected error: %s", tc.platformID, err.Error())
				return
			}
			if target != tc.expectedTarget {
				t.Fatalf("%s: expected %s got %s", tc.platformID, tc.expectedTarget, target)
			}
		})
	}
}

func TestGoCompilerEnvVars(t *testing.T) {
	testCases := []struct {
		platformID   string
		expectedVars []string
	}{
		{"desktop/windows/amd64", []string{"GOOS=windows", "GOARCH=amd64"}},
		{"desktop/windows/armv6", []string{"GOOS=windows", "GOARCH=arm", "GOARM=6"}},
		{"desktop/linux/armv5", []string{"GOOS=linux", "GOARCH=arm", "GOARM=5"}},
		{"desktop/darwin/arm64", []string{"GOOS=darwin", "GOARCH=arm64"}},
		{"web/js/wasm", []string{"GOOS=js", "GOARCH=wasm"}},
		{"web/wasi/wasm", []string{"GOOS=wasi", "GOARCH=wasm"}},
		{"desktop/wasi/wasm", []string{"GOOS=wasi", "GOARCH=wasm"}},
		{"js", []string{"GOOS=js", "GOARCH=wasm"}},
		{"cloudflare-workers", []string{"GOOS=js", "GOARCH=wasm"}},
	}

	for _, tc := range testCases {
		t.Run(tc.platformID, func(t *testing.T) {
			// Parse the platform under test.
			plat, err := bldr_platform.ParsePlatform(tc.platformID)
			if err != nil {
				t.Fatalf("%s: unexpected error: %s", tc.platformID, err.Error())
				return
			}

			// Convert to Go env vars and check the result.
			genv, err := PlatformToGoEnv(plat)
			if err != nil {
				t.Fatalf("%s: unexpected error: %s", tc.platformID, err.Error())
				return
			}
			if !slices.Equal(genv, tc.expectedVars) {
				t.Fatalf("%s: expected %v got %v", tc.platformID, tc.expectedVars, genv)
			}
		})
	}
}
