//go:build !js

package releasewasm

import "testing"

func TestResolveReleaseWasmCompiler(t *testing.T) {
	for _, tc := range []struct {
		name     string
		goScript string
		want     releaseWasmCompiler
	}{
		{name: "default", want: releaseWasmCompilerGo},
		{name: "goscript", goScript: "true", want: releaseWasmCompilerGoScript},
		{name: "case insensitive", goScript: "TRUE", want: releaseWasmCompilerGoScript},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Configure the release compiler selectors for this test case.
			t.Setenv(E2EReleaseWasmTinyGoEnv, "")
			t.Setenv(E2EReleaseWasmGoScriptEnv, tc.goScript)

			// Resolve the compiler selected by the test environment.
			got, err := resolveReleaseWasmCompiler()
			if err != nil {
				t.Fatal(err)
			}

			// Verify the resolved compiler matches the test case.
			if got != tc.want {
				t.Fatalf("compiler = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveReleaseWasmCompilerRejectsTinyGo(t *testing.T) {
	t.Setenv(E2EReleaseWasmTinyGoEnv, "true")
	t.Setenv(E2EReleaseWasmGoScriptEnv, "")

	if _, err := resolveReleaseWasmCompiler(); err == nil {
		t.Fatal("expected TinyGo release compiler selector to fail")
	}
}
