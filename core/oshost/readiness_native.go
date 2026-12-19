//go:build !js

package oshost

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	os_build "github.com/s4wave/spacewave/os/build"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

const (
	// envKconfigToolRoot names the dedicated Kconfig sandbox toolroot env var.
	envKconfigToolRoot = "SPACEWAVE_KCONFIG_TOOL_ROOT"
	// envSourcesToolRoot names the dedicated OS sources sandbox toolroot env var.
	envSourcesToolRoot = "SPACEWAVE_OS_SOURCES_TOOL_ROOT"
	// envSourcesToolRootBaseDirs names optional trusted parent directories for sources toolroots.
	envSourcesToolRootBaseDirs = "SPACEWAVE_OS_SOURCES_TOOL_ROOT_BASE_DIRS"
	// envBuildToolRoot names the dedicated OS build sandbox toolroot env var.
	envBuildToolRoot = "SPACEWAVE_OS_BUILD_TOOL_ROOT"
	// envBuildToolRootDigest names the SHA-256 digest pinning the OS build toolroot.
	envBuildToolRootDigest = "SPACEWAVE_OS_BUILD_TOOL_ROOT_DIGEST"
)

// probeHostReadiness checks Linux Bubblewrap availability and all three
// server-owned OS sandbox toolroot configurations.
func probeHostReadiness() HostReadiness {
	// Require Linux and an executable bwrap binary before checking toolroots.
	var issues []string
	var r HostReadiness
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("bwrap"); err == nil {
			r.BwrapAvailable = true
		} else {
			issues = append(issues, "bwrap binary not found on PATH")
		}
	} else {
		issues = append(issues, "OS host requires Linux (current OS: "+runtime.GOOS+")")
	}

	// Verify the Kconfig authoring toolroot path is explicit, non-root, and outside $HOME.
	if dirErr := checkDedicatedToolRootDir(os.Getenv(envKconfigToolRoot)); dirErr == "" {
		r.AuthoringReady = true
	} else {
		issues = append(issues, envKconfigToolRoot+": "+dirErr)
	}

	// Verify the OS build toolroot path and SHA-256 digest.
	buildRootPath := strings.TrimSpace(os.Getenv(envBuildToolRoot))
	buildRootDigest := strings.TrimSpace(os.Getenv(envBuildToolRootDigest))
	buildTR := &os_build.ToolRoot{HostPath: buildRootPath, Digest: buildRootDigest}
	if err := buildTR.ValidatePath(); err != nil {
		issues = append(issues, envBuildToolRoot+": "+err.Error())
	} else if dirErr := checkDedicatedToolRootDir(buildRootPath); dirErr != "" {
		issues = append(issues, envBuildToolRoot+": "+dirErr)
	} else {
		r.BuildReady = true
	}

	// Verify the OS sources toolroot configured for the sources service.
	sourcesPath := strings.TrimSpace(os.Getenv(envSourcesToolRoot))
	if srcErr := checkGuardedSourcesToolRoot(sourcesPath); srcErr == "" {
		r.SourcesReady = true
	} else {
		issues = append(issues, envSourcesToolRoot+": "+srcErr)
	}

	// Join any detected readiness failures into a single operator-facing detail string.
	if len(issues) > 0 {
		r.ReadinessDetail = strings.Join(issues, "; ")
	}
	return r
}

// checkDedicatedToolRootDir verifies raw is a clean absolute directory outside
// host "/" and user $HOME. Returns an empty string when valid.
func checkDedicatedToolRootDir(raw string) string {
	// Require a non-empty absolute path distinct from host root.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "not configured"
	}
	if !filepath.IsAbs(trimmed) {
		return "must be an absolute path"
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(trimmed))
	if err != nil {
		return "unreadable path"
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return "not a directory"
	}
	if real == "/" || real == "/usr" || real == "/etc" || real == "/var" || real == "/home" {
		return "host directory forbidden"
	}

	// Reject paths inside or enclosing user $HOME.
	if home, herr := os.UserHomeDir(); herr == nil && strings.TrimSpace(home) != "" {
		if realHome, rerr := filepath.EvalSymlinks(home); rerr == nil {
			if real == realHome || strings.HasPrefix(real, realHome+string(filepath.Separator)) ||
				strings.HasPrefix(realHome, real+string(filepath.Separator)) {
				return "must not overlap user home"
			}
		}
	}
	return ""
}

// checkGuardedSourcesToolRoot verifies raw passes symlink-aware marker
// confinement via os_sources.TrustedToolRootGuard.
func checkGuardedSourcesToolRoot(raw string) string {
	// Reject unconfigured or forbidden directories before checking the marker.
	if errMsg := checkDedicatedToolRootDir(raw); errMsg != "" {
		return errMsg
	}
	cleanRoot := filepath.Clean(strings.TrimSpace(raw))
	var baseDirs []string
	if rawBases := strings.TrimSpace(os.Getenv(envSourcesToolRootBaseDirs)); rawBases != "" {
		for _, part := range filepath.SplitList(rawBases) {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				baseDirs = append(baseDirs, trimmed)
			}
		}
	}
	if len(baseDirs) == 0 {
		baseDirs = []string{filepath.Dir(cleanRoot)}
	}
	guard := os_sources.NewTrustedToolRootGuard(baseDirs...)
	if _, err := guard.ValidateToolRoot(cleanRoot); err != nil {
		return err.Error()
	}
	return ""
}
