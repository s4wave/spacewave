package os_build

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// BuildMode selects whether the planner emits a whole-image build or a
// per-package Buildroot graph build.
type BuildMode string

const (
	// BuildModeWhole runs native solve (make show-info), whole make compile,
	// and image assembly in Forge Sandboxes.
	BuildModeWhole BuildMode = "whole"
	// BuildModeGraph runs one Forge Sandbox Task per enabled Buildroot package
	// followed by ordered assembly.
	BuildModeGraph BuildMode = "graph"
)

// BuildSpec declares the pinned inputs, digest-enforced tool root, native make
// targets, environment, and required binary image outputs for one build plan.
type BuildSpec struct {
	// WorkspaceKey is the os/workspace World object key being built.
	WorkspaceKey string
	// WorkspaceRevision is the monotonic committed workspace revision at plan time.
	WorkspaceRevision uint64
	// Board selects the target board configuration (for example, "intel/x64").
	Board string
	// Layers lists ordered SkiffOS configuration layers applied bottom-to-top.
	Layers []string
	// Mode selects whole-image or per-package graph execution.
	Mode BuildMode
	// SpaceID identifies the Space requesting sandbox execution for consent checks.
	SpaceID string
	// ToolRoot pins the isolated read-only sandbox root filesystem by SHA-256
	// digest. Host "/" fallback is forbidden.
	ToolRoot *ToolRoot
	// SkiffOSRevision pins the SkiffOS Git commit SHA.
	SkiffOSRevision string
	// BuildrootRevision pins the Buildroot Git commit SHA.
	BuildrootRevision string
	// LinuxRevision pins the Linux kernel version or commit SHA.
	LinuxRevision string
	// BuildrootConfigDigest is the SHA-256 hex digest of the resolved Buildroot .config.
	BuildrootConfigDigest string
	// LinuxConfigDigest is the SHA-256 hex digest of the resolved Linux .config.
	LinuxConfigDigest string
	// ContainerImageDigest pins the container or tool-root image digest.
	ContainerImageDigest string
	// BuildEnvDigest pins the deterministic build environment and toolchain digest.
	BuildEnvDigest string
	// ResolverVersion identifies the configuration and graph resolver version.
	ResolverVersion string
	// Reproducible records whether the saved configuration requests reproducible
	// Buildroot outputs; native solve and compile scripts respect BR2_REPRODUCIBLE
	// from the saved .config so planned and compiled package graphs always agree.
	Reproducible bool
	// MakeTarget selects the native Buildroot make target for whole builds
	// (defaults to "all" when empty).
	MakeTarget string
	// BuildJobs caps parallel make jobs (-j / BR2_JLEVEL); defaults to 4.
	BuildJobs int
	// Inputs lists the pinned UnixFS input trees materialized into the child Space.
	Inputs []PinnedInput
	// RequiredOutputs lists relative paths required inside the final images tree.
	RequiredOutputs []string
	// RequiredImages declares binary format and minimum size requirements for
	// actual image artifacts inside the primary output tree.
	RequiredImages []ImageRequirement
	// Env supplies additional deterministic KEY=VALUE variables for build steps.
	Env map[string]string
	// SolveEntrypoint optionally overrides the solve sandbox command (used by
	// specialized build adapters or focused fault-injection tests).
	SolveEntrypoint []string
	// CompileEntrypoint optionally overrides the compile sandbox command.
	CompileEntrypoint []string
	// AssembleEntrypoint optionally overrides the assemble sandbox command.
	AssembleEntrypoint []string
	// PackageEntrypoint optionally overrides each per-package sandbox command.
	PackageEntrypoint []string
	// IsolationFloor sets the minimum sandbox isolation floor; defaults to bwrap.
	IsolationFloor forge_sandbox.IsolationFloor
	// MilliCPU sets the CPU reservation in thousandths of a core; defaults to
	// BuildJobs*1000 for whole builds and 2000 for graph builds.
	MilliCPU uint64
	// MemoryBytes sets the memory reservation in bytes; defaults to 4 GiB for
	// whole builds and 2 GiB for graph builds.
	MemoryBytes uint64
}

// Validate rejects unpinned, malformed, missing-tool-root, or ambiguous specs.
func (s *BuildSpec) Validate() error {
	// Require core workspace identity, mode, and declared non-root ToolRoot.
	if s == nil {
		return errors.Wrap(ErrInvalidSpec, "spec is nil")
	}
	if err := s.ToolRoot.ValidatePath(); err != nil {
		return err
	}
	if strings.TrimSpace(s.WorkspaceKey) == "" {
		return errors.Wrap(ErrInvalidSpec, "workspace key is required")
	}
	if s.WorkspaceRevision == 0 {
		return errors.Wrap(ErrInvalidSpec, "workspace revision must be non-zero")
	}
	if strings.TrimSpace(s.Board) == "" {
		return errors.Wrap(ErrInvalidSpec, "board is required")
	}
	if s.Mode != BuildModeWhole && s.Mode != BuildModeGraph {
		return errors.Wrapf(ErrInvalidSpec, "unsupported build mode %q", s.Mode)
	}
	if s.Mode == BuildModeWhole && len(s.RequiredImages) == 0 {
		return errors.Wrap(ErrInvalidSpec, "whole build requires at least one declared RequiredImages entry")
	}

	// Require pinned repository, config, environment, and resolver digests.
	if strings.TrimSpace(s.BuildrootRevision) == "" {
		return errors.Wrap(ErrInvalidSpec, "buildroot revision pin is required")
	}
	if strings.TrimSpace(s.BuildrootConfigDigest) == "" {
		return errors.Wrap(ErrInvalidSpec, "buildroot config digest is required")
	}
	if strings.TrimSpace(s.BuildEnvDigest) == "" {
		return errors.Wrap(ErrInvalidSpec, "build env digest is required")
	}
	if strings.TrimSpace(s.ResolverVersion) == "" {
		return errors.Wrap(ErrInvalidSpec, "resolver version is required")
	}

	// Validate pinned inputs have unique plain names, source keys, and targets.
	if len(s.Inputs) == 0 {
		return errors.Wrap(ErrInvalidSpec, "at least one pinned input is required")
	}
	seenNames := make(map[string]struct{}, len(s.Inputs))
	seenTargets := make(map[string]struct{}, len(s.Inputs))
	for i, in := range s.Inputs {
		if in.Name == "" || strings.ContainsAny(in.Name, "/\\") || strings.HasPrefix(in.Name, ".") {
			return errors.Wrapf(ErrInvalidSpec, "inputs[%d] invalid name %q", i, in.Name)
		}
		if strings.TrimSpace(in.SourceKey) == "" {
			return errors.Wrapf(ErrInvalidSpec, "inputs[%d] (%s) missing source key", i, in.Name)
		}
		if _, dup := seenNames[in.Name]; dup {
			return errors.Wrapf(ErrInvalidSpec, "duplicate input name %q", in.Name)
		}
		seenNames[in.Name] = struct{}{}
		target := in.EffectiveTarget()
		if !strings.HasPrefix(target, "/") {
			return errors.Wrapf(ErrInvalidSpec, "input %q target %q must be absolute", in.Name, target)
		}
		if _, dup := seenTargets[target]; dup {
			return errors.Wrapf(ErrInvalidSpec, "duplicate sandbox mount target %q", target)
		}
		seenTargets[target] = struct{}{}
	}
	return nil
}

// CombinedConfigDigest returns a single SHA-256 hex digest binding both
// Buildroot and Linux effective configuration digests.
func (s *BuildSpec) CombinedConfigDigest() string {
	h := sha256.New()
	_, _ = h.Write([]byte("br=" + s.BuildrootConfigDigest + "\x00linux=" + s.LinuxConfigDigest + "\x00"))
	return hex.EncodeToString(h.Sum(nil))
}

// InputDigest computes the deterministic SHA-256 hex digest of every pinned
// source, config, tool root, layer, environment, and input reference in s.
func (s *BuildSpec) InputDigest() string {
	// Hash workspace identity, board, mode, tool root, and ordered layers.
	h := sha256.New()
	write := func(k, v string) {
		_, _ = h.Write([]byte(k + "=" + v + "\x00"))
	}
	write("workspace", s.WorkspaceKey)
	write("rev", strconv.FormatUint(s.WorkspaceRevision, 10))
	write("board", s.Board)
	write("mode", string(s.Mode))
	if s.ToolRoot != nil {
		write("toolroot_digest", s.ToolRoot.Digest)
	}
	for _, layer := range s.Layers {
		write("layer", layer)
	}

	// Hash pinned repository revisions and resolved configuration digests.
	write("skiffos", s.SkiffOSRevision)
	write("buildroot", s.BuildrootRevision)
	write("linux", s.LinuxRevision)
	write("br_cfg", s.BuildrootConfigDigest)
	write("linux_cfg", s.LinuxConfigDigest)

	// Hash container, build environment, resolver, make target, and reproducibility pins.
	write("container", s.ContainerImageDigest)
	write("env_digest", s.BuildEnvDigest)
	write("resolver", s.ResolverVersion)
	write("make_target", s.MakeTarget)
	write("reproducible", strconv.FormatBool(s.Reproducible))

	// Write sorted pinned inputs and required outputs so ordering never perturbs the digest.
	inputs := slices.Clone(s.Inputs)
	slices.SortFunc(inputs, func(a, b PinnedInput) int {
		return cmp.Compare(a.Name, b.Name)
	})
	for _, in := range inputs {
		rootStr := ""
		if in.RootRef != nil && !in.RootRef.GetEmpty() {
			rootStr = in.RootRef.MarshalString()
		}
		write("input", in.Name+"|"+in.SourceKey+"|"+rootStr+"|"+in.Digest+"|"+in.EffectiveTarget())
	}
	reqOuts := slices.Clone(s.RequiredOutputs)
	slices.Sort(reqOuts)
	for _, ro := range reqOuts {
		write("req_out", ro)
	}
	return hex.EncodeToString(h.Sum(nil))
}
