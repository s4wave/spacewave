package os_build_service

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pkg/errors"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_checkout "github.com/s4wave/spacewave/db/unixfs/checkout"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
)

const (
	// defaultShowInfoMilliCPU is the fallback CPU envelope for show-info sandboxes
	// when BuildSpec omits MilliCPU.
	defaultShowInfoMilliCPU = 2000
	// defaultShowInfoMemoryBytes is the fallback memory envelope (2 GiB) for
	// show-info sandboxes when BuildSpec omits MemoryBytes.
	defaultShowInfoMemoryBytes = 2 << 30
	// showInfoOutTarget is the writable sandbox mount path where defaultShowInfoScript
	// exports the olddefconfig-normalized Buildroot .config without colliding with
	// Forge's /tmp/out mount.
	showInfoOutTarget = "/tmp/showinfo-out"
	// maxResolvedConfigBytes bounds the resolved Buildroot .config read back from
	// the sandbox. A complete Buildroot .config is well under 1 MiB.
	maxResolvedConfigBytes = 16 << 20
)

// defaultShowInfoScript executes native Buildroot olddefconfig and show-info
// inside an offline Bubblewrap sandbox against /tmp/in/cfg/buildroot.config,
// optional /tmp/in/cfg/linux.config (full custom config) or
// /tmp/in/cfg/linux.fragment (defconfig fragment), BR2_EXTERNAL/SW_BR2_EXTERNAL,
// SW_TARGET_OPT (BR2_TARGET_OPTIMIZATION), symlink-mirrored /tmp/in/dl (so
// Buildroot flock succeeds offline), and BR2_PER_PACKAGE_DIRECTORIES=y for
// graph mode, exporting the resolved .config to /tmp/showinfo-out/resolved.config.
const defaultShowInfoScript = `set -eu
mkdir -p /tmp/work/out /tmp/work/dl /tmp/work/home /tmp/work/ccache
BR_DIR=""
if [ -f /tmp/in/buildroot/Makefile ]; then
  BR_DIR="/tmp/in/buildroot"
elif [ -f /tmp/in/skiffos/buildroot/Makefile ]; then
  BR_DIR="/tmp/in/skiffos/buildroot"
elif [ -f /opt/buildroot/Makefile ]; then
  BR_DIR="/opt/buildroot"
else
  echo "missing pinned Buildroot Makefile under /tmp/in/buildroot, /tmp/in/skiffos/buildroot, or /opt/buildroot" >&2
  exit 2
fi
if [ -f /tmp/in/cfg/buildroot.config ]; then
  cp /tmp/in/cfg/buildroot.config /tmp/work/out/.config
elif [ -f /tmp/in/cfg/.config ]; then
  cp /tmp/in/cfg/.config /tmp/work/out/.config
else
  echo "missing pinned Buildroot config under /tmp/in/cfg" >&2
  exit 2
fi
set --
if [ -f /tmp/in/cfg/linux.config ]; then
  cp /tmp/in/cfg/linux.config /tmp/work/linux.config
  set -- "$@" \
    BR2_LINUX_KERNEL_USE_DEFCONFIG= \
    BR2_LINUX_KERNEL_USE_ARCH_DEFAULT_CONFIG= \
    BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG=y \
    BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES= \
    BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE=/tmp/work/linux.config
elif [ -f /tmp/in/cfg/linux.fragment ]; then
  cp /tmp/in/cfg/linux.fragment /tmp/work/linux.fragment
  existing_frags=$(sed -n 's/^BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="\(.*\)"$/\1/p' /tmp/work/out/.config | tail -n 1)
  case " $existing_frags " in
    *" /tmp/work/linux.fragment "*|*" /tmp/in/cfg/linux.fragment "*) new_frags="$existing_frags" ;;
    *) new_frags="${existing_frags:+${existing_frags} }/tmp/work/linux.fragment" ;;
  esac
  set -- "$@" "BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES=$new_frags"
fi
EXT_TREES="${SW_BR2_EXTERNAL:-${BR2_EXTERNAL:-}}"
if [ -n "$EXT_TREES" ]; then
  set -- "$@" "BR2_EXTERNAL=$EXT_TREES"
fi
if [ -n "${SW_TARGET_OPT:-}" ]; then
  set -- "$@" "BR2_TARGET_OPTIMIZATION=${SW_TARGET_OPT}"
fi
if [ "${SW_BUILD_MODE:-graph}" = "graph" ]; then
  grep -v -E '^(# )?BR2_PER_PACKAGE_DIRECTORIES([= ]|$)' /tmp/work/out/.config > /tmp/work/out/.config.ppd || true
  printf '%s\n' 'BR2_PER_PACKAGE_DIRECTORIES=y' >> /tmp/work/out/.config.ppd
  mv /tmp/work/out/.config.ppd /tmp/work/out/.config
  set -- "$@" BR2_PER_PACKAGE_DIRECTORIES=y
fi
if [ -d /tmp/in/dl ]; then
  if cp -as /tmp/in/dl/. /tmp/work/dl/ 2>/dev/null; then
    :
  else
    (
      cd /tmp/in/dl
      find . -type d | while IFS= read -r d; do
        mkdir -p "/tmp/work/dl/$d"
      done
      find . \( -type f -o -type l \) | while IFS= read -r f; do
        ln -sf "/tmp/in/dl/$f" "/tmp/work/dl/$f"
      done
    )
  fi
fi
make -C "$BR_DIR" O=/tmp/work/out BR2_DL_DIR=/tmp/work/dl BR2_CCACHE_DIR=/tmp/work/ccache KCONFIG_NOTIMESTAMP=1 "$@" olddefconfig >&2
if [ -d /tmp/showinfo-out ] && [ -f /tmp/work/out/.config ]; then
  cp /tmp/work/out/.config /tmp/showinfo-out/resolved.config
fi
exec make -C "$BR_DIR" O=/tmp/work/out BR2_DL_DIR=/tmp/work/dl BR2_CCACHE_DIR=/tmp/work/ccache --no-print-directory "$@" show-info
`

// SandboxShowInfoEvaluator executes make show-info strictly inside a Forge
// Bubblewrap SandboxRuntime with NETWORK_MODE_NONE, digest-verified ToolRoot,
// and DevicePolicy consent. It never falls back to unsandboxed host make.
type SandboxShowInfoEvaluator struct {
	// runtime executes the Bubblewrap-isolated evaluation process.
	runtime forge_sandbox.SandboxRuntime
	// consent enforces local DevicePolicy consent for the parent Space.
	consent forge_sandbox.PolicyConsent
	// entrypoint optionally overrides the command executed inside the sandbox.
	entrypoint []string
}

// NewSandboxShowInfoEvaluator constructs a Bubblewrap-isolated ShowInfoEvaluator.
func NewSandboxShowInfoEvaluator(
	runtime forge_sandbox.SandboxRuntime,
	consent forge_sandbox.PolicyConsent,
	entrypoint []string,
) *SandboxShowInfoEvaluator {
	return &SandboxShowInfoEvaluator{
		runtime:    runtime,
		consent:    consent,
		entrypoint: slices.Clone(entrypoint),
	}
}

// EvaluateShowInfo stages req.MaterializedInputs from the disposable child
// Space into an ephemeral read-only bind directory (matching forge/lib/sandbox),
// runs make olddefconfig + make show-info inside offline bwrap, stops the
// sandbox cleanly, and returns stdout JSON bytes.
func (e *SandboxShowInfoEvaluator) EvaluateShowInfo(ctx context.Context, req ShowInfoRequest) ([]byte, error) {
	res, err := e.EvaluateShowInfoResult(ctx, req)
	if err != nil {
		return nil, err
	}
	return res.RawJSON, nil
}

// EvaluateShowInfoResult runs make olddefconfig and make show-info inside an
// offline Bubblewrap sandbox and returns both raw show-info JSON and the
// olddefconfig-normalized Buildroot .config read back from /tmp/showinfo-out.
func (e *SandboxShowInfoEvaluator) EvaluateShowInfoResult(ctx context.Context, req ShowInfoRequest) (*ShowInfoResult, error) {
	// Fail closed when no Bubblewrap runtime, child WorldState, or verified ToolRoot is present.
	if e == nil || e.runtime == nil {
		return nil, errors.Wrap(ErrShowInfoFailed, "bwrap sandbox runtime is required for make show-info")
	}
	if req.ChildWS == nil || req.Spec == nil {
		return nil, errors.Wrap(ErrShowInfoFailed, "child world state and build spec are required")
	}
	if err := req.ToolRootVerifier.Verify(req.Spec.ToolRoot); err != nil {
		return nil, errors.Wrapf(ErrShowInfoFailed, "verify tool root: %v", err)
	}

	// Stage materialized child Space UnixFS inputs into a private ephemeral temp dir
	// plus an isolated writable showinfo-out dir for olddefconfig .config readback.
	stageRoot, err := os.MkdirTemp("", "sw-os-showinfo-*")
	if err != nil {
		return nil, errors.Wrapf(ErrShowInfoFailed, "create show-info stage dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(stageRoot) }()
	outDir := filepath.Join(stageRoot, "showinfo-out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, errors.Wrapf(ErrShowInfoFailed, "create show-info out dir: %v", err)
	}
	stagedMounts, err := stageMaterializedInputsReadOnly(ctx, req, stageRoot)
	if err != nil {
		return nil, errors.Wrapf(ErrShowInfoFailed, "stage pinned inputs: %v", err)
	}

	// Build the offline Bubblewrap SandboxSpec matching os/build/plan.go and check consent.
	spec := buildShowInfoSandboxSpec(req.Spec, stagedMounts, outDir, e.entrypoint)
	if e.consent != nil {
		if err := e.consent.CheckConsent(ctx, req.ParentSpaceID, forge_sandbox.BackendBwrap, spec); err != nil {
			return nil, errors.Wrapf(ErrAccessDenied, "sandbox consent denied make show-info: %v", err)
		}
	}

	// Execute make olddefconfig + make show-info inside bwrap and read back resolved.config.
	raw, err := runShowInfoSandbox(ctx, e.runtime, req, spec)
	if err != nil {
		if errors.Is(err, forge_sandbox.ErrPolicyDenied) || errors.Is(err, forge_sandbox.ErrBackendUnavailable) {
			return nil, errors.Wrapf(ErrAccessDenied, "make show-info sandbox refused: %v", err)
		}
		return nil, errors.Wrapf(ErrShowInfoFailed, "%v", err)
	}
	resolvedCfg, err := readSandboxResolvedConfig(outDir)
	if err != nil {
		return nil, errors.Wrapf(ErrShowInfoFailed, "read resolved Buildroot config: %v", err)
	}
	return &ShowInfoResult{
		RawJSON:        raw,
		ResolvedConfig: resolvedCfg,
	}, nil
}

// readSandboxResolvedConfig reads the resolved.config the sandbox left in
// outDir, or returns nil if it left none. The sandbox chose what is there, so
// only a regular file of at most maxResolvedConfigBytes is read: a symlink
// would name a host file and a FIFO would never end.
func readSandboxResolvedConfig(outDir string) ([]byte, error) {
	// Look up the file without following a symlink.
	cfgPath := filepath.Join(outDir, "resolved.config")
	info, err := os.Lstat(cfgPath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// Refuse anything but a regular file of a plausible size.
	if !info.Mode().IsRegular() {
		return nil, errors.Errorf("resolved.config is not a regular file: %s", info.Mode().Type())
	}
	if info.Size() > maxResolvedConfigBytes {
		return nil, errors.Errorf("resolved.config is %d bytes, more than %d", info.Size(), maxResolvedConfigBytes)
	}
	return os.ReadFile(cfgPath)
}

// runShowInfoSandbox launches spec on runtime, guarantees Stop teardown, and
// returns non-empty stdout JSON bytes.
func runShowInfoSandbox(
	ctx context.Context,
	runtime forge_sandbox.SandboxRuntime,
	req ShowInfoRequest,
	spec *forge_sandbox.SandboxSpec,
) ([]byte, error) {
	// Launch the offline bwrap sandbox and capture stdout JSON + stderr diagnostics.
	var stdout, stderr bytes.Buffer
	runtimeID := "os-showinfo-" + sanitizeIdentifier(req.RunID)
	startRes, err := runtime.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID: runtimeID,
		SpaceID:   req.ParentSpaceID,
		Spec:      spec,
		Stdout:    &stdout,
		Stderr:    &stderr,
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = runtime.Stop(context.WithoutCancel(ctx), runtimeID)
	}()

	// Wait for completion, verify zero exit code, and require non-empty JSON output.
	exitCode, outStr, err := startRes.Wait(ctx)
	if err != nil || exitCode != 0 {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(outStr)
		}
		if detail != "" {
			return nil, errors.Errorf("make show-info exited with code %d: %s", exitCode, detail)
		}
		if err != nil {
			return nil, err
		}
		return nil, errors.Errorf("make show-info exited with code %d", exitCode)
	}
	if stdout.Len() == 0 && strings.TrimSpace(outStr) != "" {
		stdout.WriteString(outStr)
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return nil, errors.New("make show-info produced empty output")
	}
	return raw, nil
}

// stagedInputMount pairs one checked-out host directory with its sandbox mount target.
type stagedInputMount struct {
	hostDir string
	target  string
}

// stageMaterializedInputsReadOnly checks out every materialized child Space
// input tree into stageRoot/<name> in deterministic sorted name order.
func stageMaterializedInputsReadOnly(
	ctx context.Context,
	req ShowInfoRequest,
	stageRoot string,
) ([]stagedInputMount, error) {
	// Sort inputs deterministically before checking out each UnixFS root ref.
	sortedInputs := slices.Clone(req.Spec.Inputs)
	slices.SortFunc(sortedInputs, func(a, b os_build.PinnedInput) int {
		return strings.Compare(a.Name, b.Name)
	})
	staged := make([]stagedInputMount, 0, len(sortedInputs))
	err := req.ChildWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Start over on a replay.
		staged = staged[:0]

		// Check out each materialized UnixFS tree into its own subdirectory under stageRoot.
		for _, in := range sortedInputs {
			ref := req.MaterializedInputs[in.Name]
			if ref == nil || ref.GetEmpty() {
				continue
			}
			hostDir := filepath.Join(stageRoot, in.Name)
			if err := os.MkdirAll(hostDir, 0o755); err != nil {
				return err
			}
			inCs := cs.Clone()
			inCs.SetRootRef(ref)
			fsCursor := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, inCs, nil)
			handle, herr := unixfs.NewFSHandle(fsCursor)
			if herr != nil {
				fsCursor.Release()
				return herr
			}
			cerr := unixfs_checkout.Checkout(ctx, hostDir, handle, nil)
			handle.Release()
			if cerr != nil {
				return cerr
			}
			staged = append(staged, stagedInputMount{hostDir: hostDir, target: in.EffectiveTarget()})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return staged, nil
}

// buildShowInfoSandboxSpec builds an offline Bubblewrap SandboxSpec matching
// os/build/plan.go's ToolRoot, read-only input binds, tmpfs /tmp, writable
// showinfo-out readback dir, scaled resource limits, and Env.
func buildShowInfoSandboxSpec(
	spec *os_build.BuildSpec,
	staged []stagedInputMount,
	outDir string,
	customEntrypoint []string,
) *forge_sandbox.SandboxSpec {
	// Configure tmpfs /tmp scratch, writable showinfo-out readback, and read-only host binds.
	mounts := make([]*forge_sandbox.Mount, 0, len(staged)+2)
	mounts = append(mounts, &forge_sandbox.Mount{
		Kind:   forge_sandbox.MountKind_MOUNT_KIND_TMPFS,
		Target: "/tmp",
	})
	if strings.TrimSpace(outDir) != "" {
		mounts = append(mounts, &forge_sandbox.Mount{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND,
			Source:   outDir,
			Target:   showInfoOutTarget,
			ReadOnly: false,
		})
	}
	for _, m := range staged {
		mounts = append(mounts, &forge_sandbox.Mount{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND,
			Source:   m.hostDir,
			Target:   m.target,
			ReadOnly: true,
		})
	}

	// Build deterministic environment matching os/build/plan.go and graph-native-scripts.go.
	entrypoint := []string{"/bin/sh", "-ec"}
	args := []string{defaultShowInfoScript}
	if len(customEntrypoint) > 0 {
		entrypoint = []string{customEntrypoint[0]}
		args = slices.Clone(customEntrypoint[1:])
	}
	mode := string(spec.Mode)
	if mode == "" {
		mode = string(os_build.BuildModeGraph)
	}
	env := map[string]string{
		"PATH":                    "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"LC_ALL":                  "C",
		"TERM":                    "dumb",
		"HOME":                    "/tmp/work/home",
		"USER":                    "spacewave",
		"SOURCE_DATE_EPOCH":       "1700000000",
		"TMPDIR":                  "/tmp/work",
		"BR2_CCACHE_DIR":          "/tmp/work/ccache",
		"SW_STEP":                 "solve",
		"SW_BUILD_MODE":           mode,
		"SW_BOARD":                spec.Board,
		"SW_LAYERS":               strings.Join(spec.Layers, ","),
		"SW_SKIFFOS_REV":          spec.SkiffOSRevision,
		"SW_BUILDROOT_REV":        spec.BuildrootRevision,
		"SW_BUILDROOT_CFG_DIGEST": spec.BuildrootConfigDigest,
		"SW_LINUX_CFG_DIGEST":     spec.LinuxConfigDigest,
		"SW_TOOLROOT_DIGEST":      spec.ToolRoot.Digest,
	}
	maps.Copy(env, spec.Env)

	// Scale CPU and memory from spec (derived from approved Device), never starving at 512 MiB.
	milliCPU := spec.MilliCPU
	if milliCPU == 0 {
		milliCPU = defaultShowInfoMilliCPU
	}
	memBytes := spec.MemoryBytes
	if memBytes == 0 {
		memBytes = defaultShowInfoMemoryBytes
	}

	// Bind the verified non-root ToolRoot as "/" (host "/" is forbidden).
	return &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{
					HostPath: spec.ToolRoot.HostPath,
				},
			},
		},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Mounts:         mounts,
		Env:            env,
		Entrypoint:     entrypoint,
		Args:           args,
		Workdir:        "/tmp",
		MilliCpu:       milliCPU,
		MemoryBytes:    memBytes,
		Backend: &forge_sandbox.SandboxSpec_Bwrap{
			Bwrap: &forge_sandbox.BwrapBackendConfig{
				DieWithParent: true,
			},
		},
	}
}

// sanitizeIdentifier keeps only lowercase ASCII alphanumerics and dashes for
// sandbox runtime IDs.
func sanitizeIdentifier(raw string) string {
	// Fold characters into lowercase ASCII alphanumerics and single hyphens.
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return fmt.Sprintf("run-%d", 0)
	}
	return out
}

// _ enforces interface compliance at compile time.
var (
	_ ShowInfoEvaluator         = (*SandboxShowInfoEvaluator)(nil)
	_ ResolvedShowInfoEvaluator = (*SandboxShowInfoEvaluator)(nil)
)
