package bldr_sandbox

import (
	"strings"

	"github.com/pkg/errors"
)

const (
	// DefaultFrontendSocketDir is the container mountpoint directory holding the
	// single per-build live frontend Unix domain socket under
	// NETWORK_MODE_SPACE_ONLY.
	DefaultFrontendSocketDir = "/run/spacewave"
	// DefaultFrontendSocketName is the Unix socket filename created inside
	// DefaultFrontendSocketDir by `bldr frontend-socket`.
	DefaultFrontendSocketName = "frontend.sock"
	// DefaultFrontendSocketPath is the default Unix domain socket path served by
	// `bldr frontend-socket` inside the sandbox container.
	DefaultFrontendSocketPath = DefaultFrontendSocketDir + "/" + DefaultFrontendSocketName
)

// FrontendSocketArgs constructs the deterministic argument vector for invoking
// `bldr frontend-socket` inside a NETWORK_MODE_SPACE_ONLY sandbox container.
func FrontendSocketArgs(
	workspaceDir string,
	sdkDir string,
	socketPath string,
	configPath string,
	routePrefix string,
) []string {
	// Default empty paths to the canonical sandbox contract.
	if workspaceDir == "" {
		workspaceDir = DefaultWorkspaceDir
	}
	if sdkDir == "" {
		sdkDir = DefaultSDKDir
	}
	if socketPath == "" {
		socketPath = DefaultFrontendSocketPath
	}
	if configPath == "" {
		configPath = "bldr.yaml"
	}

	// Emit the subcommand and explicit flag pairs in a stable order.
	return []string{
		"frontend-socket",
		"--workspace", workspaceDir,
		"--sdk", sdkDir,
		"--socket", socketPath,
		"--config", configPath,
		"--route-prefix", routePrefix,
	}
}

// ValidateSourceChange checks one workspace file edit before applying it inside
// the sandboxed live frontend workspace. It rejects non-canonical or escaping
// paths, reserved `.bldr` and `node_modules` subtrees, and unknown change kinds.
func ValidateSourceChange(change *SandboxSourceChange) (string, error) {
	// Require a non-nil change with a supported change kind.
	if change == nil {
		return "", errors.New("sandbox source change is required")
	}
	switch change.GetKind() {
	case SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_ADD,
		SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_CHANGE,
		SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_UNLINK:
	default:
		return "", errors.Errorf("invalid sandbox source change kind %v", change.GetKind())
	}

	// Normalize the workspace-relative path and forbid reserved local state trees.
	normPath, err := NormalizeRelativePath(change.GetPath())
	if err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(normPath, "/")
	if first == ".bldr" || first == "node_modules" {
		return "", errors.Wrapf(ErrUnsafePath, "reserved workspace path %q", normPath)
	}
	return normPath, nil
}
