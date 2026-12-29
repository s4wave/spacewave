//go:build !js

package releasewasm

import (
	"os"
	"strings"

	"github.com/pkg/errors"
)

const (
	// E2EReleaseWasmTinyGoEnv was the legacy TinyGo release selector, now rejected.
	E2EReleaseWasmTinyGoEnv = "E2E_RELEASE_WASM_TINYGO"
	// E2EReleaseWasmGoScriptEnv selects GoScript for release-wasm e2e builds.
	E2EReleaseWasmGoScriptEnv = "E2E_RELEASE_WASM_GOSCRIPT"
)

type releaseWasmCompiler string

const (
	releaseWasmCompilerGo       releaseWasmCompiler = "go"
	releaseWasmCompilerGoScript releaseWasmCompiler = "goscript"
)

func resolveReleaseWasmCompiler() (releaseWasmCompiler, error) {
	// Reject the removed TinyGo browser release lane explicitly.
	if strings.EqualFold(strings.TrimSpace(os.Getenv(E2EReleaseWasmTinyGoEnv)), "true") {
		return "", errors.Errorf("%s is no longer supported: TinyGo browser builds are removed; use %s=true", E2EReleaseWasmTinyGoEnv, E2EReleaseWasmGoScriptEnv)
	}

	// Select GoScript when requested, otherwise keep the standard Go release lane.
	if strings.EqualFold(strings.TrimSpace(os.Getenv(E2EReleaseWasmGoScriptEnv)), "true") {
		return releaseWasmCompilerGoScript, nil
	}
	return releaseWasmCompilerGo, nil
}
