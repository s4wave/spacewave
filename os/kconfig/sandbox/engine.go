package os_kconfig_sandbox

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

const (
	// sandboxSourceTarget is the read-only mount point for the pinned source root.
	sandboxSourceTarget = "/tmp/kconfig/src"
	// sandboxExtraPrefix prefixes read-only mount points for out-of-tree dirs.
	sandboxExtraPrefix = "/tmp/kconfig/extra"
	// sandboxLinuxSourceTarget is the read-only mount point for optional Linux sources.
	sandboxLinuxSourceTarget = "/tmp/kconfig/linux-src"
	// sandboxLinuxTarballTarget is the read-only mount point for optional Linux tarballs.
	sandboxLinuxTarballTarget = "/tmp/kconfig/linux-dl"
	// sandboxBuildrootHostTarget is the read-only mount point for trusted worker
	// Buildroot host/ cross-toolchain sysroots in final Linux board parity mode.
	sandboxBuildrootHostTarget = "/tmp/kconfig/buildroot-host"
	// sandboxScratchTarget is the writable scratch directory inside the container.
	sandboxScratchTarget = "/tmp/kconfig/scratch"
	// sandboxIOTarget is the writable per-call request/response directory.
	sandboxIOTarget = "/tmp/kconfig/io"
	// sandboxHelperTarget is the read-only helper binary path inside the container.
	sandboxHelperTarget = "/tmp/kconfig/bin/kconfig-eval"
	// sandboxRequestFile is the protobuf EvaluateRequest filename written inside sandboxIOTarget.
	sandboxRequestFile = "request.pb"
	// sandboxResponseFile is the protobuf response filename written by the helper.
	sandboxResponseFile = "response.pb"
	// defaultEvalTimeout bounds a single sandboxed native Kconfig evaluation.
	defaultEvalTimeout = 5 * time.Minute
	// defaultStopTimeout bounds sandbox process cleanup after exit or cancellation.
	defaultStopTimeout = 10 * time.Second
	// maxResponseBytes caps response.pb reads to bound host memory usage.
	maxResponseBytes = 64 << 20
	// defaultMilliCPU reserves 2 vCPUs for sandboxed Kconfig solving.
	defaultMilliCPU = 2000
	// defaultMemoryBytes reserves 2 GiB for sandboxed Kconfig solving.
	defaultMemoryBytes = 2 << 30
	// maxSymlinkHops bounds chained symlink resolution to match OS SYMLOOP_MAX.
	maxSymlinkHops = 40
)

var (
	// ErrSandboxRequired reports that no Forge SandboxRuntime is configured.
	ErrSandboxRequired = errors.New("kconfig sandbox: forge sandbox runtime is required")
	// ErrHelperUnavailable reports that the sandboxed Kconfig helper binary is missing.
	ErrHelperUnavailable = errors.New("kconfig sandbox: helper binary is unavailable")
	// ErrToolRootRequired reports that no explicit dedicated trusted tool root was configured.
	ErrToolRootRequired = errors.New("kconfig sandbox: dedicated trusted tool root is required")
	// ErrToolRootInvalid reports that the configured tool root is missing, is host /,
	// or exposes or resides under the user's home or forbidden host directories.
	ErrToolRootInvalid = errors.New("kconfig sandbox: invalid dedicated tool root")
	// ErrBuildrootHostInvalid reports that the configured trusted Buildroot host/
	// cross-toolchain sysroot is missing, invalid, or contains escaping symlinks.
	ErrBuildrootHostInvalid = errors.Wrap(os_kconfig.ErrMissingSource, "kconfig sandbox: invalid trusted buildroot host sysroot")
	// ErrUntrustedHostPath reports that a request supplied a host path outside
	// trusted worker configuration or declared container mounts.
	ErrUntrustedHostPath = errors.New("kconfig sandbox: client-chosen host path is forbidden")
	// ErrMissingPin reports that a required pinned source version or domain is absent.
	ErrMissingPin = errors.Wrap(os_kconfig.ErrMissingSource, "kconfig sandbox: required source pin is missing")
	// ErrSourceSymlinkEscape reports that a mounted source directory contains an
	// absolute or escaping symlink.
	ErrSourceSymlinkEscape = errors.New("kconfig sandbox: source tree contains escaping symlink")
)

// Engine implements os_kconfig.Engine by running native Kconfig evaluation
// exclusively inside a Forge SandboxRuntime (Bubblewrap, NETWORK_MODE_NONE,
// explicit dedicated trusted ToolRoot, optional trusted BuildrootHostDir
// projection, read-only pinned sources, and DevicePolicy consent).
type Engine struct {
	// cfg retains the immutable sandbox runtime, consent, tool root, toolchain, and binary config.
	cfg Config
	// seq generates monotonic per-engine runtime identifiers.
	seq atomic.Uint64
}

// NewEngine constructs a Forge-sandboxed Kconfig engine.
func NewEngine(cfg Config) *Engine {
	if strings.TrimSpace(cfg.BackendID) == "" {
		cfg.BackendID = forge_sandbox.BackendBwrap
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultEvalTimeout
	}
	return &Engine{cfg: cfg}
}

// SmokeCheck verifies that the configured dedicated ToolRoot, optional trusted
// BuildrootHostDir, Forge SandboxRuntime, and DevicePolicy consent can execute
// "make --version" inside Bubblewrap with NETWORK_MODE_NONE.
func (e *Engine) SmokeCheck(ctx context.Context) error {
	// Fail closed unless runtime, policy consent, dedicated tool root, and optional host sysroot are valid.
	if e == nil || e.cfg.Runtime == nil {
		return ErrSandboxRequired
	}
	if e.cfg.Consent == nil {
		return errors.Wrap(forge_sandbox.ErrPolicyDenied, "kconfig sandbox: policy consent gate is required")
	}
	toolRoot, err := validateToolRoot(e.cfg.ToolRoot)
	if err != nil {
		return err
	}
	if strings.TrimSpace(e.cfg.BuildrootHostDir) != "" {
		if _, err := validateBuildrootHostDir(e.cfg.BuildrootHostDir); err != nil {
			return err
		}
	}

	// Build a minimal isolated spec running make --version inside toolRoot.
	spec := buildSmokeSpec(toolRoot)
	if err := e.checkAdmission(ctx, spec); err != nil {
		return err
	}

	// Launch the smoke check in Bubblewrap and guarantee Stop cleanup.
	runCtx, cancel := context.WithTimeout(ctx, e.cfg.Timeout)
	defer cancel()
	runtimeID := "kconfig-smoke-" + strconv.FormatUint(e.seq.Add(1), 10)
	startRes, err := e.cfg.Runtime.Start(runCtx, &forge_sandbox.StartRequest{
		SpaceID:   e.cfg.SpaceID,
		RuntimeID: runtimeID,
		Spec:      spec,
	})
	if err != nil {
		return errors.Wrap(err, "start kconfig toolroot smoke check")
	}
	defer e.stopRuntime(ctx, runtimeID)

	// Confirm make --version exited 0 and emitted version output.
	exitCode, output, waitErr := startRes.Wait(runCtx)
	if waitErr != nil || exitCode != 0 {
		return errors.Errorf("kconfig toolroot smoke check (make --version) failed (exit %d): %s", exitCode, strings.TrimSpace(output))
	}
	if strings.TrimSpace(output) == "" {
		return errors.New("kconfig toolroot smoke check: make --version produced empty output")
	}
	return nil
}

// Catalog loads a pinned Buildroot or Linux Kconfig menu and symbol catalog
// inside Forge sandbox isolation.
func (e *Engine) Catalog(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainCatalog, error) {
	// Run the catalog operation inside the Forge sandbox.
	raw, err := e.run(ctx, OpCatalog, req)
	if err != nil {
		return nil, err
	}

	// Decode the protobuf DomainCatalog emitted by the helper.
	cat := new(os_kconfig.DomainCatalog)
	if err := cat.UnmarshalVT(raw); err != nil {
		return nil, errors.Wrap(err, "unmarshal sandboxed domain catalog")
	}
	return cat, nil
}

// Evaluate runs baseline, edited, and round-trip Kconfig solving inside Forge
// sandbox isolation.
func (e *Engine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	// Run the evaluate operation inside the Forge sandbox.
	raw, err := e.run(ctx, OpEvaluate, req)
	if err != nil {
		return nil, err
	}

	// Decode the protobuf DomainResolution emitted by the helper.
	res := new(os_kconfig.DomainResolution)
	if err := res.UnmarshalVT(raw); err != nil {
		return nil, errors.Wrap(err, "unmarshal sandboxed domain resolution")
	}
	return res, nil
}

// run validates policy, tool root, trusted cross-toolchain, pins, helper binary,
// and source symlink safety, translates paths into fixed container mounts,
// launches the Forge sandbox, enforces cleanup, and reads response.pb.
func (e *Engine) run(ctx context.Context, op string, req *os_kconfig.EvaluateRequest) ([]byte, error) {
	// Fail closed when runtime, consent gate, request, domain, or required pins are missing.
	if e == nil || e.cfg.Runtime == nil {
		return nil, ErrSandboxRequired
	}
	if e.cfg.Consent == nil {
		return nil, errors.Wrap(forge_sandbox.ErrPolicyDenied, "kconfig sandbox: policy consent gate is required")
	}
	if req == nil {
		return nil, errors.New("kconfig sandbox: evaluate request is required")
	}
	if err := validateRequestPins(req); err != nil {
		return nil, err
	}

	// Validate dedicated tool root, helper binary, trusted cross-toolchain, and source root.
	toolRoot, err := validateToolRoot(e.cfg.ToolRoot)
	if err != nil {
		return nil, err
	}
	if err := validateHelperBinary(e.cfg.HelperBinary); err != nil {
		return nil, err
	}
	trustedHostDir, err := resolveTrustedBuildrootHostDir(e.cfg.BuildrootHostDir, req.BuildrootHostDir)
	if err != nil {
		return nil, err
	}
	sourceRoot, err := validateSourceDir(req.SourceRoot)
	if err != nil {
		return nil, err
	}

	// Prepare the isolated scratch directory and per-call request/response directory.
	scratchDir, err := prepareScratchDir(req.ScratchDir)
	if err != nil {
		return nil, err
	}
	ioDir, err := createCallIODir(e.cfg.WorkBaseDir)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(ioDir)

	// Translate host directories into explicit read-only and scratch container mounts.
	translated, mounts, err := translateRequestAndMounts(req, sourceRoot, scratchDir, ioDir, e.cfg.HelperBinary, trustedHostDir)
	if err != nil {
		return nil, err
	}
	spec := buildSandboxSpec(toolRoot, op, mounts)

	// Enforce backend isolation capabilities and DevicePolicy consent before launch.
	if err := e.checkAdmission(ctx, spec); err != nil {
		return nil, err
	}

	// Serialize the container-scoped EvaluateRequest protobuf before starting the sandbox.
	reqBytes, err := MarshalEvaluateRequest(translated)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(ioDir, sandboxRequestFile), reqBytes, 0o600); err != nil {
		return nil, errors.Wrap(err, "write sandbox kconfig request")
	}

	// Launch the isolated helper and guarantee Stop cleanup on every exit path.
	runCtx, cancel := context.WithTimeout(ctx, e.cfg.Timeout)
	defer cancel()
	runtimeID := "kconfig-" + op + "-" + strconv.FormatUint(e.seq.Add(1), 10)
	startRes, err := e.cfg.Runtime.Start(runCtx, &forge_sandbox.StartRequest{
		SpaceID:   e.cfg.SpaceID,
		RuntimeID: runtimeID,
		Spec:      spec,
	})
	if err != nil {
		return nil, errors.Wrap(err, "start kconfig sandbox")
	}
	defer e.stopRuntime(ctx, runtimeID)

	// Wait for the sandboxed evaluation to finish and preserve domain sentinel errors.
	exitCode, output, waitErr := startRes.Wait(runCtx)
	if waitErr != nil || exitCode != 0 {
		return nil, classifySandboxFailure(op, exitCode, output, waitErr)
	}

	// Read response.pb only as a bounded regular file, refusing symlinks.
	return readBoundedRegularFile(filepath.Join(ioDir, sandboxResponseFile), maxResponseBytes)
}

// checkAdmission verifies runtime isolation capabilities and DevicePolicy
// consent before starting a sandbox process.
func (e *Engine) checkAdmission(ctx context.Context, spec *forge_sandbox.SandboxSpec) error {
	// The generic gate also serves non-Space workloads. Kconfig always needs a Space.
	if strings.TrimSpace(e.cfg.SpaceID) == "" {
		return errors.Wrap(forge_sandbox.ErrPolicyDenied, "kconfig sandbox: missing Space ID")
	}

	// Check isolation before asking the policy gate to admit the request.
	caps, err := e.cfg.Runtime.Capabilities(ctx)
	if err != nil {
		return errors.Wrap(err, "query sandbox capabilities")
	}
	if err := forge_sandbox.ValidateBackendCapabilities(spec, caps); err != nil {
		return err
	}
	return e.cfg.Consent.CheckConsent(ctx, e.cfg.SpaceID, e.cfg.BackendID, spec)
}

// stopRuntime terminates and reaps runtimeID with a bounded cancellation-free timeout.
func (e *Engine) stopRuntime(ctx context.Context, runtimeID string) {
	stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), defaultStopTimeout)
	defer stopCancel()
	_, _ = e.cfg.Runtime.Stop(stopCtx, runtimeID)
}

// validateRequestPins fails closed when req lacks a supported domain or when a
// Linux evaluation omits its pinned kernel version.
func validateRequestPins(req *os_kconfig.EvaluateRequest) error {
	// Require a supported Kconfig domain before mounting or starting the sandbox.
	switch req.Domain {
	case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT:
		return nil
	case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX:
		if req.SourcePin == nil || strings.TrimSpace(req.SourcePin.GetRevision()) == "" {
			return errors.Wrap(ErrMissingPin, "linux kernel revision pin is required")
		}
		return nil
	default:
		return errors.Wrapf(os_kconfig.ErrInvalidDomain, "unsupported kconfig domain %s", req.Domain.String())
	}
}

// resolveTrustedBuildrootHostDir enforces that only a trusted worker-configured
// Buildroot host/ sysroot can be projected into Bubblewrap, rejecting any
// client-chosen reqHostDir that was not configured on the worker.
func resolveTrustedBuildrootHostDir(configuredHostDir, reqHostDir string) (string, error) {
	// Reject any request-supplied BuildrootHostDir when the worker configured none.
	cfgTrim := strings.TrimSpace(configuredHostDir)
	reqTrim := strings.TrimSpace(reqHostDir)
	if cfgTrim == "" {
		if reqTrim != "" {
			return "", errors.Wrapf(ErrUntrustedHostPath, "request buildroot_host_dir %q rejected when worker has no trusted buildroot host dir", reqTrim)
		}
		return "", nil
	}

	// Validate the trusted worker Buildroot host/ sysroot before comparing reqHostDir.
	realCfg, err := validateBuildrootHostDir(cfgTrim)
	if err != nil {
		return "", err
	}
	if reqTrim != "" {
		realReq, rerr := filepath.EvalSymlinks(filepath.Clean(reqTrim))
		if rerr != nil || filepath.Clean(realReq) != realCfg {
			return "", errors.Wrapf(ErrUntrustedHostPath, "request buildroot_host_dir %q does not match trusted worker config", reqTrim)
		}
	}
	return realCfg, nil
}

// validateBuildrootHostDir validates a trusted worker-configured Buildroot
// host/ sysroot directory, refusing missing directories, forbidden host roots,
// directories exposing $HOME, empty bin/ trees, and any escaping symlinks.
func validateBuildrootHostDir(hostDir string) (string, error) {
	// Require a non-empty, absolute path before resolving symlinks.
	trimmed := strings.TrimSpace(hostDir)
	if trimmed == "" {
		return "", nil
	}
	if !filepath.IsAbs(trimmed) {
		return "", errors.Wrapf(ErrBuildrootHostInvalid, "buildroot host dir %q must be absolute", trimmed)
	}

	// Resolve symlinks and confirm the canonical path is an existing directory.
	cleaned := filepath.Clean(trimmed)
	real, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", errors.Wrapf(ErrBuildrootHostInvalid, "resolve %q: %v", cleaned, err)
	}
	real = filepath.Clean(real)
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return "", errors.Wrapf(ErrBuildrootHostInvalid, "%q is not a directory", real)
	}

	// Refuse host root / and top-level host directories, as well as $HOME or its ancestors.
	switch real {
	case "/", "/home", "/Users", "/root", "/etc", "/var", "/tmp", "/private/tmp", "/proc", "/sys", "/dev", "/run", "/opt":
		return "", errors.Wrapf(ErrBuildrootHostInvalid, "host directory %q is forbidden as buildroot host dir", real)
	}
	if home, herr := os.UserHomeDir(); herr == nil && strings.TrimSpace(home) != "" {
		realHome := filepath.Clean(home)
		if evalHome, eerr := filepath.EvalSymlinks(realHome); eerr == nil {
			realHome = filepath.Clean(evalHome)
		}
		if _, containsHome := subpathWithin(real, realHome); containsHome {
			return "", errors.Wrapf(ErrBuildrootHostInvalid, "buildroot host dir %q would expose user home %q", real, realHome)
		}
	}

	// Require a populated bin/ directory and verify zero symlinks escape real.
	binDir := filepath.Join(real, "bin")
	binEntries, err := os.ReadDir(binDir)
	if err != nil || len(binEntries) == 0 {
		return "", errors.Wrapf(ErrBuildrootHostInvalid, "%q lacks populated bin/ toolchain directory", real)
	}
	if err := validateBuildrootHostSymlinks(real, binDir); err != nil {
		return "", err
	}
	return real, nil
}

// validateBuildrootHostSymlinks verifies that every symlink in absRoot resolves
// strictly inside absRoot even across chained symlinks, and that symlinks under
// binDir are relative only.
func validateBuildrootHostSymlinks(absRoot, binDir string) error {
	return filepath.WalkDir(absRoot, func(curr string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.Type()&fs.ModeSymlink == 0 {
			return walkErr
		}
		return checkSymlinkChainWithinRoot(absRoot, curr, true, binDir, ErrBuildrootHostInvalid)
	})
}

// classifySandboxFailure formats a sandbox helper exit failure while preserving
// typed os_kconfig sentinel errors across the process boundary.
func classifySandboxFailure(op string, exitCode int, output string, waitErr error) error {
	// Match known os_kconfig sentinels emitted on helper stderr.
	detail := strings.TrimSpace(output)
	for _, sentinel := range []error{
		os_kconfig.ErrMissingSource,
		os_kconfig.ErrInvalidDomain,
		os_kconfig.ErrReadOnlySourceModified,
		os_kconfig.ErrNativeToolUnavailable,
	} {
		if detail != "" && strings.Contains(detail, sentinel.Error()) {
			return errors.Wrapf(sentinel, "kconfig sandbox %s failed (exit %d): %s", op, exitCode, detail)
		}
	}
	if detail != "" {
		return errors.Errorf("kconfig sandbox %s failed (exit %d): %s", op, exitCode, detail)
	}
	if waitErr != nil {
		return errors.Wrapf(waitErr, "kconfig sandbox %s failed (exit %d)", op, exitCode)
	}
	return errors.Errorf("kconfig sandbox %s exited with status %d", op, exitCode)
}

// validateToolRoot enforces an explicit dedicated trusted tool root directory
// and refuses empty paths, host /, forbidden host directories, and user home
// directories or their ancestors/descendants.
func validateToolRoot(toolRoot string) (string, error) {
	// Require a non-empty, absolute path before resolving symlinks.
	trimmed := strings.TrimSpace(toolRoot)
	if trimmed == "" {
		return "", ErrToolRootRequired
	}
	if !filepath.IsAbs(trimmed) {
		return "", errors.Wrapf(ErrToolRootInvalid, "tool root %q must be an absolute path", trimmed)
	}

	// Resolve symlinks and confirm the canonical path is an existing directory.
	cleaned := filepath.Clean(trimmed)
	real, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", errors.Wrapf(ErrToolRootInvalid, "resolve %q: %v", cleaned, err)
	}
	real = filepath.Clean(real)
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return "", errors.Wrapf(ErrToolRootInvalid, "%q is not a directory", real)
	}

	// Refuse host root / and top-level host system or user directories directly.
	switch real {
	case "/", "/home", "/Users", "/root", "/etc", "/var", "/tmp", "/private/tmp", "/proc", "/sys", "/dev", "/run", "/opt":
		return "", errors.Wrapf(ErrToolRootInvalid, "host directory %q is forbidden as tool root", real)
	}

	// Refuse user home directory, any ancestor containing home, or any path inside home.
	if home, herr := os.UserHomeDir(); herr == nil && strings.TrimSpace(home) != "" {
		realHome := filepath.Clean(home)
		if evalHome, eerr := filepath.EvalSymlinks(realHome); eerr == nil {
			realHome = filepath.Clean(evalHome)
		}
		if _, containsHome := subpathWithin(real, realHome); containsHome {
			return "", errors.Wrapf(ErrToolRootInvalid, "tool root %q would expose user home %q", real, realHome)
		}
		if _, insideHome := subpathWithin(realHome, real); insideHome {
			return "", errors.Wrapf(ErrToolRootInvalid, "tool root %q must not live inside user home %q", real, realHome)
		}
	}
	return real, nil
}

// validateHelperBinary verifies that the configured helper binary exists as a
// regular non-symlink file on the host.
func validateHelperBinary(helperPath string) error {
	// Lstat ensures a symlink cannot redirect the helper binary mount.
	trimmed := strings.TrimSpace(helperPath)
	if trimmed == "" {
		return ErrHelperUnavailable
	}
	info, err := os.Lstat(trimmed)
	if err != nil {
		return errors.Wrapf(ErrHelperUnavailable, "%s: %v", trimmed, err)
	}
	if !info.Mode().IsRegular() {
		return errors.Wrapf(ErrHelperUnavailable, "%s is not a regular file", trimmed)
	}
	return nil
}

// validateSourceDir verifies that sourceRoot exists as an absolute directory
// containing no absolute or escaping symlinks.
func validateSourceDir(sourceRoot string) (string, error) {
	// Clean and verify the staged source directory exists.
	trimmed := strings.TrimSpace(sourceRoot)
	if trimmed == "" {
		return "", errors.New("kconfig sandbox: source root is required")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", errors.Wrap(err, "resolve source root")
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", errors.Errorf("kconfig sandbox: source root %q is not a readable directory", abs)
	}

	// Refuse any source directory containing absolute or escaping symlinks.
	if err := validateNoEscapingSymlinks(abs); err != nil {
		return "", err
	}
	return abs, nil
}

// validateNoEscapingSymlinks walks root and refuses any absolute symlink,
// symlink loop, or chained relative symlink whose resolution escapes root.
func validateNoEscapingSymlinks(root string) error {
	// Canonicalize root before walking so component-wise Lstat stays consistent.
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return err
	}
	realRoot = filepath.Clean(realRoot)
	return filepath.WalkDir(realRoot, func(curr string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.Type()&fs.ModeSymlink == 0 {
			return walkErr
		}
		return checkSymlinkWithinRoot(realRoot, curr)
	})
}

// checkSymlinkWithinRoot rejects an absolute symlink, symlink loop, or chained
// relative symlink whose component-by-component resolution escapes absRoot.
func checkSymlinkWithinRoot(absRoot, linkPath string) error {
	return checkSymlinkChainWithinRoot(absRoot, linkPath, false, "", ErrSourceSymlinkEscape)
}

// checkSymlinkChainWithinRoot resolves linkPath component-by-component within
// canonical absRoot, following intermediate symlinks up to maxSymlinkHops and
// rejecting any escape, loop, or forbidden absolute link.
func checkSymlinkChainWithinRoot(
	absRoot string,
	linkPath string,
	allowAbsWithinRoot bool,
	forbidAbsDir string,
	errSentinel error,
) error {
	// Read the initial link target and seed the resolution stack and queue.
	target, err := os.Readlink(linkPath)
	if err != nil {
		return errors.Wrapf(errSentinel, "readlink %s: %v", linkPath, err)
	}
	var stack []string
	var pending []string
	if filepath.IsAbs(target) {
		if !allowAbsWithinRoot {
			return errors.Wrapf(errSentinel, "absolute symlink %s -> %s", linkPath, target)
		}
		if forbidAbsDir != "" {
			if _, inForbid := subpathWithin(forbidAbsDir, linkPath); inForbid {
				return errors.Wrapf(errSentinel, "absolute symlink in bin/ is forbidden: %s -> %s", linkPath, target)
			}
		}
		rest, ok := trimAbsRootPrefix(absRoot, target)
		if !ok {
			return errors.Wrapf(errSentinel, "escaping absolute symlink %s -> %s", linkPath, target)
		}
		pending = splitSymlinkComponents(rest)
	} else {
		relParent, ok := subpathWithin(absRoot, filepath.Dir(linkPath))
		if !ok {
			return errors.Wrapf(errSentinel, "symlink outside root %s", linkPath)
		}
		if relParent != "." && relParent != "" {
			stack = strings.Split(filepath.ToSlash(relParent), "/")
		}
		pending = splitSymlinkComponents(target)
	}

	// Resolve every path component iteratively, following intermediate symlinks.
	hops := 1
	for len(pending) > 0 {
		comp := pending[0]
		pending = pending[1:]
		if comp == "" || comp == "." {
			continue
		}
		if comp == ".." {
			if len(stack) == 0 {
				return errors.Wrapf(errSentinel, "escaping symlink %s -> %s", linkPath, target)
			}
			stack = stack[:len(stack)-1]
			continue
		}

		// Inspect the next component on disk without following it automatically.
		candidate := filepath.Join(append([]string{absRoot}, append(stack, comp)...)...)
		info, lerr := os.Lstat(candidate)
		if os.IsNotExist(lerr) {
			stack = append(stack, comp)
			continue
		}
		if lerr != nil {
			return errors.Wrapf(errSentinel, "lstat %s while resolving %s -> %s: %v", candidate, linkPath, target, lerr)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			stack = append(stack, comp)
			continue
		}

		// Expand intermediate symlinks within the hop budget and confine targets.
		hops++
		if hops > maxSymlinkHops {
			return errors.Wrapf(errSentinel, "symlink chain depth exceeded for %s -> %s", linkPath, target)
		}
		subTarget, rerr := os.Readlink(candidate)
		if rerr != nil {
			return errors.Wrapf(errSentinel, "readlink %s while resolving %s -> %s: %v", candidate, linkPath, target, rerr)
		}
		if filepath.IsAbs(subTarget) {
			if !allowAbsWithinRoot {
				return errors.Wrapf(errSentinel, "chained absolute symlink %s -> %s via %s -> %s", linkPath, target, candidate, subTarget)
			}
			rest, ok := trimAbsRootPrefix(absRoot, subTarget)
			if !ok {
				return errors.Wrapf(errSentinel, "escaping chained absolute symlink %s -> %s via %s -> %s", linkPath, target, candidate, subTarget)
			}
			stack = nil
			pending = append(splitSymlinkComponents(rest), pending...)
			continue
		}
		pending = append(splitSymlinkComponents(subTarget), pending...)
	}
	return nil
}

// trimAbsRootPrefix checks that target starts with canonical absRoot as a raw
// path prefix and returns the trailing subpath.
func trimAbsRootPrefix(absRoot, target string) (string, bool) {
	sep := string(filepath.Separator)
	if target == absRoot {
		return "", true
	}
	if strings.HasPrefix(target, absRoot+sep) {
		return target[len(absRoot)+len(sep):], true
	}
	return "", false
}

// splitSymlinkComponents splits a slash-normalized symlink target into path
// segments without collapsing parent-directory traversals.
func splitSymlinkComponents(target string) []string {
	raw := strings.Split(filepath.ToSlash(target), "/")
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg == "" || seg == "." {
			continue
		}
		out = append(out, seg)
	}
	return out
}

// prepareScratchDir ensures the isolated writable scratch directory and its
// private HOME subdirectory exist.
func prepareScratchDir(scratchDir string) (string, error) {
	// Create the scratch root and a private HOME subdirectory inside it.
	trimmed := strings.TrimSpace(scratchDir)
	if trimmed == "" {
		return "", errors.New("kconfig sandbox: scratch dir is required")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", errors.Wrap(err, "resolve scratch dir")
	}
	if err := os.MkdirAll(filepath.Join(abs, "home"), 0o755); err != nil {
		return "", errors.Wrap(err, "create scratch dir")
	}
	return abs, nil
}

// createCallIODir allocates a private per-invocation request/response directory.
func createCallIODir(baseDir string) (string, error) {
	// Ensure baseDir exists when specified before creating the temp dir.
	trimmed := strings.TrimSpace(baseDir)
	if trimmed != "" {
		if err := os.MkdirAll(trimmed, 0o700); err != nil {
			return "", errors.Wrap(err, "create sandbox io base dir")
		}
	}
	dir, err := os.MkdirTemp(trimmed, "s4wave-kconfig-io-*")
	if err != nil {
		return "", errors.Wrap(err, "create sandbox io dir")
	}
	return dir, nil
}

// translateRequestAndMounts builds the container-scoped EvaluateRequest and the
// ordered Forge Mount list, mounting every source and optional trusted
// Buildroot host sysroot read-only.
func translateRequestAndMounts(
	req *os_kconfig.EvaluateRequest,
	sourceRoot string,
	scratchDir string,
	ioDir string,
	helperBinary string,
	trustedBuildrootHostDir string,
) (*os_kconfig.EvaluateRequest, []*forge_sandbox.Mount, error) {
	// Seed the mandatory tmpfs, read-only source, helper, scratch, and io mounts.
	mounts := []*forge_sandbox.Mount{
		{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
		{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: sourceRoot, Target: sandboxSourceTarget, ReadOnly: true},
		{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: helperBinary, Target: sandboxHelperTarget, ReadOnly: true},
		{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: scratchDir, Target: sandboxScratchTarget, ReadOnly: false},
		{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: ioDir, Target: sandboxIOTarget, ReadOnly: false},
	}

	// Bind optional verified Linux source, tarball, and trusted Buildroot host dirs strictly read-only.
	linuxSrcTarget := ""
	if dir := strings.TrimSpace(req.LinuxSourceDir); dir != "" {
		abs, err := validateSourceDir(dir)
		if err != nil {
			return nil, nil, err
		}
		linuxSrcTarget = sandboxLinuxSourceTarget
		mounts = append(mounts, &forge_sandbox.Mount{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND,
			Source:   abs,
			Target:   linuxSrcTarget,
			ReadOnly: true,
		})
	}
	linuxTarTarget := ""
	if dir := strings.TrimSpace(req.LinuxTarballDir); dir != "" {
		abs, err := validateSourceDir(dir)
		if err != nil {
			return nil, nil, err
		}
		linuxTarTarget = sandboxLinuxTarballTarget
		mounts = append(mounts, &forge_sandbox.Mount{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND,
			Source:   abs,
			Target:   linuxTarTarget,
			ReadOnly: true,
		})
	}
	buildrootHostTarget := ""
	if req.Domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX && trustedBuildrootHostDir != "" {
		buildrootHostTarget = sandboxBuildrootHostTarget
		mounts = append(mounts, &forge_sandbox.Mount{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND,
			Source:   trustedBuildrootHostDir,
			Target:   buildrootHostTarget,
			ReadOnly: true,
		})
	}

	// Map out-of-tree directories into read-only /tmp/kconfig/extra/<n> mounts.
	extraMounts := make(map[string]string)
	mapReadOnlyDir := func(hostDir string) (string, error) {
		// Resolve the host directory and reuse /tmp/kconfig/src when it sits inside sourceRoot.
		trimmed := strings.TrimSpace(hostDir)
		if trimmed == "" {
			return "", nil
		}
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			return "", errors.Wrapf(err, "resolve read-only dir %q", trimmed)
		}
		if rel, ok := subpathWithin(sourceRoot, abs); ok {
			if rel == "." {
				return sandboxSourceTarget, nil
			}
			return path.Join(sandboxSourceTarget, filepath.ToSlash(rel)), nil
		}

		// Reuse an existing extra mount or verify symlink safety and bind /tmp/kconfig/extra/<n>.
		if target, exists := extraMounts[abs]; exists {
			return target, nil
		}
		if _, err := validateSourceDir(abs); err != nil {
			return "", err
		}
		target := sandboxExtraPrefix + "/" + strconv.Itoa(len(extraMounts))
		extraMounts[abs] = target
		mounts = append(mounts, &forge_sandbox.Mount{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND,
			Source:   abs,
			Target:   target,
			ReadOnly: true,
		})
		return target, nil
	}

	// Translate Buildroot external and patch directory slices into container paths.
	extDirs, err := mapDirSlice(req.BuildrootExternalDirs, mapReadOnlyDir)
	if err != nil {
		return nil, nil, err
	}
	brPatchesDirs, err := mapDirSlice(req.BuildrootPatchesDirs, mapReadOnlyDir)
	if err != nil {
		return nil, nil, err
	}
	kernelPatchesDirs, err := mapDirSlice(req.KernelPatchesDirs, mapReadOnlyDir)
	if err != nil {
		return nil, nil, err
	}

	// Translate U-Boot patch and rootfs overlay directory slices into container paths.
	ubootPatchesDirs, err := mapDirSlice(req.UbootPatchesDirs, mapReadOnlyDir)
	if err != nil {
		return nil, nil, err
	}
	rootOverlayDirs, err := mapDirSlice(req.RootOverlayDirs, mapReadOnlyDir)
	if err != nil {
		return nil, nil, err
	}

	// Translate domain and Buildroot fragment layer directories into container paths.
	layers, err := mapFragmentLayers(req.Layers, mapReadOnlyDir)
	if err != nil {
		return nil, nil, err
	}
	buildrootLayers, err := mapFragmentLayers(req.BuildrootLayers, mapReadOnlyDir)
	if err != nil {
		return nil, nil, err
	}

	// Assemble the container-scoped EvaluateRequest with zero host paths.
	translated := &os_kconfig.EvaluateRequest{
		Domain:                   req.Domain,
		SourceRoot:               sandboxSourceTarget,
		ScratchDir:               sandboxScratchTarget,
		WorkspaceName:            req.WorkspaceName,
		Arch:                     req.Arch,
		LinuxSourceDir:           linuxSrcTarget,
		LinuxTarballDir:          linuxTarTarget,
		BuildrootHostDir:         buildrootHostTarget,
		Layers:                   layers,
		BuildrootLayers:          buildrootLayers,
		BuildrootConfig:          bytes.Clone(req.BuildrootConfig),
		BuildrootExternalDirs:    extDirs,
		BuildrootPatchesDirs:     brPatchesDirs,
		KernelPatchesDirs:        kernelPatchesDirs,
		UbootPatchesDirs:         ubootPatchesDirs,
		RootOverlayDirs:          rootOverlayDirs,
		TargetOptimization:       req.TargetOptimization,
		SkiffVersion:             req.SkiffVersion,
		SkiffVersionCommit:       req.SkiffVersionCommit,
		DraftRevision:            req.DraftRevision,
		Edits:                    req.Edits,
		ExistingOverrideFragment: req.ExistingOverrideFragment,
		FragmentTargetPath:       req.FragmentTargetPath,
		SourcePin:                req.SourcePin,
	}
	return translated, mounts, nil
}

// mapDirSlice translates every non-empty directory path in dirs using mapFn.
func mapDirSlice(dirs []string, mapFn func(string) (string, error)) ([]string, error) {
	if len(dirs) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		mapped, err := mapFn(dir)
		if err != nil {
			return nil, err
		}
		if mapped != "" {
			out = append(out, mapped)
		}
	}
	return out, nil
}

// mapFragmentLayers clones layers while translating each layer's Dir via mapFn.
func mapFragmentLayers(
	layers []*os_kconfig.FragmentLayer,
	mapFn func(string) (string, error),
) ([]*os_kconfig.FragmentLayer, error) {
	if len(layers) == 0 {
		return nil, nil
	}
	out := make([]*os_kconfig.FragmentLayer, 0, len(layers))
	for _, layer := range layers {
		if layer == nil {
			continue
		}
		mappedDir, err := mapFn(layer.Dir)
		if err != nil {
			return nil, err
		}
		out = append(out, &os_kconfig.FragmentLayer{
			Name:   layer.Name,
			Origin: layer.Origin,
			Dir:    mappedDir,
			Files:  slices.Clone(layer.Files),
		})
	}
	return out, nil
}

// buildSandboxSpec constructs the Forge Bubblewrap SandboxSpec rooted at the
// explicit dedicated toolRoot with network disabled and clean deterministic env.
func buildSandboxSpec(toolRoot, op string, mounts []*forge_sandbox.Mount) *forge_sandbox.SandboxSpec {
	return &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{HostPath: toolRoot},
			},
		},
		Mounts:             mounts,
		Workdir:            sandboxScratchTarget,
		MilliCpu:           defaultMilliCPU,
		MemoryBytes:        defaultMemoryBytes,
		StopTimeoutSeconds: uint32(defaultStopTimeout / time.Second),
		Env: map[string]string{
			"PATH":         "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"HOME":         sandboxScratchTarget + "/home",
			"TMPDIR":       "/tmp",
			"LC_ALL":       "C",
			"SHELL":        "/bin/sh",
			"CONFIG_SHELL": "/bin/sh",
			"NM":           "nm",
			"OBJCOPY":      "objcopy",
			"RUSTC":        "rustc",
		},
		Entrypoint: []string{sandboxHelperTarget},
		Args: []string{
			"--op", op,
			"--req", path.Join(sandboxIOTarget, sandboxRequestFile),
			"--out", path.Join(sandboxIOTarget, sandboxResponseFile),
		},
		Backend: &forge_sandbox.SandboxSpec_Bwrap{
			Bwrap: &forge_sandbox.BwrapBackendConfig{
				DieWithParent: true,
			},
		},
	}
}

// buildSmokeSpec constructs a minimal Forge Bubblewrap spec running make --version
// inside the explicit dedicated toolRoot with network disabled.
func buildSmokeSpec(toolRoot string) *forge_sandbox.SandboxSpec {
	return &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{HostPath: toolRoot},
			},
		},
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
		},
		Workdir:            "/tmp",
		MilliCpu:           defaultMilliCPU,
		MemoryBytes:        defaultMemoryBytes,
		StopTimeoutSeconds: uint32(defaultStopTimeout / time.Second),
		Env: map[string]string{
			"PATH":         "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"HOME":         "/tmp",
			"TMPDIR":       "/tmp",
			"LC_ALL":       "C",
			"SHELL":        "/bin/sh",
			"CONFIG_SHELL": "/bin/sh",
		},
		Entrypoint: []string{"make"},
		Args:       []string{"--version"},
		Backend: &forge_sandbox.SandboxSpec_Bwrap{
			Bwrap: &forge_sandbox.BwrapBackendConfig{
				DieWithParent: true,
			},
		},
	}
}

// subpathWithin reports whether target is equal to or nested beneath root.
func subpathWithin(root, target string) (string, bool) {
	// Compute the relative path and reject parent-directory escapes.
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return "", false
	}
	if rel == "." {
		return ".", true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// readBoundedRegularFile reads a regular non-symlink file capped at maxBytes.
func readBoundedRegularFile(filePath string, maxBytes int64) ([]byte, error) {
	// Lstat prevents following a symlink planted inside the sandbox io directory.
	info, err := os.Lstat(filePath)
	if err != nil {
		return nil, errors.Wrap(err, "stat sandbox response")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.Errorf("kconfig sandbox: response %q is not a regular file", filePath)
	}
	if info.Size() > maxBytes {
		return nil, errors.Errorf("kconfig sandbox: response size %d exceeds limit %d", info.Size(), maxBytes)
	}
	return os.ReadFile(filePath)
}

// _ is a type assertion.
var _ os_kconfig.Engine = (*Engine)(nil)
