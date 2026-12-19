//go:build !js

package spacewave_compose

import (
	"os"
	"path/filepath"
	"strings"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

const (
	// EnvOSBuildToolRoot configures the server-owned isolated read-only build
	// tool root directory path. Host "/" and relative paths are rejected.
	EnvOSBuildToolRoot = "SPACEWAVE_OS_BUILD_TOOL_ROOT"
	// EnvOSBuildToolRootDigest pins the required 64-character lowercase SHA-256
	// hex digest of EnvOSBuildToolRoot.
	EnvOSBuildToolRootDigest = "SPACEWAVE_OS_BUILD_TOOL_ROOT_DIGEST"
	// EnvOSBuildEnvDigest optionally pins the server-owned build environment
	// digest; when empty, the validated ToolRoot digest is used.
	EnvOSBuildEnvDigest = "SPACEWAVE_OS_BUILD_ENV_DIGEST"
)

// NativeOSBuildConfig holds server-owned native runtime settings for
// OSBuildService. None of these fields are ever accepted from RPC callers.
type NativeOSBuildConfig struct {
	// ToolRoot pins the server-owned isolated build tool root directory and digest.
	ToolRoot *os_build.ToolRoot
	// DefaultBuildEnvDigest pins the server-owned build environment digest.
	DefaultBuildEnvDigest string
	// SourcesToolRoot optionally pins the server-owned dedicated toolroot for
	// os/sources/service.AssembleForBuildRun.
	SourcesToolRoot *forge_sandbox.SandboxRoot
	// SourcesToolRootGuard enforces symlink-aware dedicated toolroot confinement.
	SourcesToolRootGuard *os_sources.TrustedToolRootGuard
	// Runtime optionally overrides the Bubblewrap SandboxRuntime in tests.
	Runtime forge_sandbox.SandboxRuntime
}

// LoadNativeOSBuildConfig reads and validates server-owned OSBuildService
// runtime configuration from process environment variables. It fails closed
// when the tool root or digest is absent, relative, host "/", or malformed.
func LoadNativeOSBuildConfig() (NativeOSBuildConfig, error) {
	// Read server-owned tool root path, digest, and optional build env digest.
	rootPath := strings.TrimSpace(os.Getenv(EnvOSBuildToolRoot))
	rootDigest := strings.TrimSpace(os.Getenv(EnvOSBuildToolRootDigest))
	envDigest := strings.TrimSpace(os.Getenv(EnvOSBuildEnvDigest))
	toolRoot := &os_build.ToolRoot{
		HostPath: rootPath,
		Digest:   rootDigest,
	}

	// Validate the tool root statically so host "/" or bad digests never load.
	if err := toolRoot.ValidatePath(); err != nil {
		return NativeOSBuildConfig{}, err
	}
	if envDigest == "" {
		envDigest = toolRoot.Digest
	}

	// Reuse the single shared LoadNativeOSSourcesConfig helper when an explicit
	// sources toolroot is configured; when unset, construct a validated fallback
	// TrustedToolRootGuard for toolRoot so sources assembly fallback works only
	// when toolRoot itself carries the dedicated marker and confinement.
	var sourcesRoot *forge_sandbox.SandboxRoot
	var sourcesGuard *os_sources.TrustedToolRootGuard
	if strings.TrimSpace(os.Getenv(EnvOSSourcesToolRoot)) != "" {
		if srcCfg, srcErr := LoadNativeOSSourcesConfig(); srcErr == nil {
			sourcesRoot = srcCfg.ToolRoot
			sourcesGuard = srcCfg.ToolRootGuard
		}
	} else {
		sourcesGuard = buildFallbackSourcesToolRootGuard(toolRoot.HostPath)
	}
	return NativeOSBuildConfig{
		ToolRoot:              toolRoot,
		DefaultBuildEnvDigest: envDigest,
		SourcesToolRoot:       sourcesRoot,
		SourcesToolRootGuard:  sourcesGuard,
	}, nil
}

// buildFallbackSourcesToolRootGuard constructs a TrustedToolRootGuard confined
// to EnvOSSourcesToolRootBaseDirs (or toolRootPath's parent directory) and
// returns it only when toolRootPath passes symlink-aware marker validation.
func buildFallbackSourcesToolRootGuard(toolRootPath string) *os_sources.TrustedToolRootGuard {
	// Resolve trusted base directories from EnvOSSourcesToolRootBaseDirs or toolRootPath's parent.
	cleanRoot := filepath.Clean(strings.TrimSpace(toolRootPath))
	if cleanRoot == "" || cleanRoot == "/" {
		return nil
	}
	var baseDirs []string
	if rawBases := strings.TrimSpace(os.Getenv(EnvOSSourcesToolRootBaseDirs)); rawBases != "" {
		for _, part := range filepath.SplitList(rawBases) {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				baseDirs = append(baseDirs, trimmed)
			}
		}
	}
	if len(baseDirs) == 0 {
		baseDirs = []string{filepath.Dir(cleanRoot)}
	}

	// Enforce symlink-aware confinement and marker check before returning the fallback guard.
	guard := os_sources.NewTrustedToolRootGuard(baseDirs...)
	if _, err := guard.ValidateToolRoot(cleanRoot); err != nil {
		return nil
	}
	return guard
}
