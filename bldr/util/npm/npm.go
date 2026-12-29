package npm

import (
	"context"
	"os"
	oexec "os/exec"
	"path/filepath"
	"strings"

	"github.com/aperturerobotics/util/autobun"
	"github.com/aperturerobotics/util/exec"
	"github.com/sirupsen/logrus"
)

// BunTool installs the npm package pkg and returns a command that runs its
// executable bin with args.
//
// pkg is the package name with a pinned version, such as @electron/asar@4.3.0.
// The package installs once into stateDir/bun-tools/<bin> through
// EnsureBunAdd, which gives the directory its own download cache and install
// lock. Concurrent builds therefore share one install instead of racing on
// Bun's global cache. The command runs in the tool directory, so path
// arguments must be absolute.
func BunTool(ctx context.Context, le *logrus.Entry, stateDir, pkg, bin string, args ...string) (*oexec.Cmd, error) {
	// Ensure the package is installed into the shared tool directory.
	toolDir := filepath.Join(stateDir, "bun-tools", bin)
	if err := EnsureBunAdd(ctx, le, stateDir, toolDir, pkg); err != nil {
		return nil, err
	}
	bunPath, err := ResolveBunPath(ctx, le, stateDir)
	if err != nil {
		return nil, err
	}

	// Build the bun command that runs the tool binary in the tool directory.
	cmd := exec.NewCmd(ctx, bunPath, append([]string{"run", bin}, args...)...)
	cmd.Dir = toolDir
	return cmd, nil
}

// OfflineEnv enables offline Bun execution (--offline and PATH-only binary
// lookup) when set to a truthy value such as "1" or "true".
const OfflineEnv = "BLDR_OFFLINE"

// BunInstall runs "bun install" with the given arguments.
func BunInstall(ctx context.Context, le *logrus.Entry, stateDir string, installArgs ...string) (*oexec.Cmd, error) {
	// Resolve the bun binary and assemble the install arguments.
	bunPath, err := ResolveBunPath(ctx, le, stateDir)
	if err != nil {
		return nil, err
	}

	// Build the install command with the release-age guard and offline flag.
	args := append([]string{"install"}, bunMinimumReleaseAgeArg()...)
	if isOfflineEnv() {
		args = append(args, "--offline")
	}
	args = append(args, installArgs...)
	return exec.NewCmd(ctx, bunPath, args...), nil
}

// BunAdd runs "bun add" to add a package.
func BunAdd(ctx context.Context, le *logrus.Entry, stateDir string, addArgs ...string) (*oexec.Cmd, error) {
	// Resolve the bun binary and assemble the add arguments.
	bunPath, err := ResolveBunPath(ctx, le, stateDir)
	if err != nil {
		return nil, err
	}

	// Build the add command with the release-age guard.
	args := append([]string{"add"}, bunMinimumReleaseAgeArg()...)
	args = append(args, addArgs...)
	return exec.NewCmd(ctx, bunPath, args...), nil
}

func bunMinimumReleaseAgeArg() []string {
	minAge := os.Getenv("BLDR_BUN_MINIMUM_RELEASE_AGE")
	if minAge == "" {
		minAge = "0"
	}
	return []string{"--minimum-release-age=" + minAge}
}

// isOfflineEnv reports whether OfflineEnv requests offline Bun execution.
func isOfflineEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(OfflineEnv))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// ResolveBunPath resolves the path to the bun binary.
// If bun is in PATH, returns that path.
// If not, downloads bun to stateDir and returns that path unless OfflineEnv
// is enabled. If stateDir is empty and bun is not in PATH, returns an error.
func ResolveBunPath(ctx context.Context, le *logrus.Entry, stateDir string) (string, error) {
	// Offline sandboxes resolve bun exclusively from the toolchain PATH.
	if stateDir == "" || isOfflineEnv() {
		return oexec.LookPath("bun")
	}

	// Use autobun to ensure bun is available
	return autobun.EnsureBun(ctx, le, stateDir, autobun.DefaultBunVersion)
}
