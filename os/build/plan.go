package os_build

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/controllerbus/controller/configset"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// StepKind classifies one Forge Task inside a build Plan.
type StepKind string

const (
	// StepKindSolve composes layers and runs native Buildroot make show-info.
	StepKindSolve StepKind = "solve"
	// StepKindCompile runs a whole-workspace native make build inside a Forge Sandbox.
	StepKindCompile StepKind = "compile"
	// StepKindPackage builds one Buildroot package from read-only predecessor trees.
	StepKindPackage StepKind = "package"
	// StepKindAssemble merges verified build trees into downloadable image outputs.
	StepKindAssemble StepKind = "assemble"
)

// defaultMilliCPU is the fallback CPU reservation when BuildSpec omits MilliCPU.
const defaultMilliCPU = 1000

// defaultMemoryBytes is the fallback memory reservation when BuildSpec omits MemoryBytes.
const defaultMemoryBytes = 512 << 20

// defaultBuildJobs caps Buildroot make parallelism when BuildSpec omits BuildJobs.
const defaultBuildJobs = 4

// Plan holds a frozen, content-addressed Forge build plan tied to one saved
// workspace revision, digest-verified ToolRoot, and pinned input digest.
type Plan struct {
	// RunID uniquely identifies this build run.
	RunID string
	// JobKey is the Forge Job World object key inside the child Space.
	JobKey string
	// Mode records whether this plan executes a whole build or a package graph.
	Mode BuildMode
	// WorkspaceKey is the os/workspace object key this plan targets.
	WorkspaceKey string
	// WorkspaceRevision is the committed workspace revision frozen at plan time.
	WorkspaceRevision uint64
	// InputDigest is the SHA-256 hex digest of every pinned input at plan time.
	InputDigest string
	// PlanDigest is the deterministic SHA-256 hex digest of the frozen plan.
	PlanDigest string
	// ChildSpaceID identifies the isolated child Space bound to this plan.
	ChildSpaceID string
	// ToolRoot holds the digest-pinned isolated root filesystem bound into every sandbox.
	ToolRoot *ToolRoot
	// PrimaryOutputStep names the final step whose OutputTree produces the
	// downloadable image artifact (typically "assemble").
	PrimaryOutputStep string
	// PrimaryOutputTree names the UnixFS output tree verified against RequiredOutputs
	// and RequiredImages (typically "images").
	PrimaryOutputTree string
	// RequiredOutputs lists relative paths that must exist in PrimaryOutputTree.
	RequiredOutputs []string
	// RequiredImages declares binary format and minimum size requirements checked
	// against PrimaryOutputTree before PhaseSucceeded.
	RequiredImages []ImageRequirement
	// RequireShowInfo enforces strict real Buildroot show-info.json validation on
	// solve's output before PhaseSucceeded.
	RequireShowInfo bool
	// ShowInfoPins supplies the BuildPins used to validate solve's show-info.json.
	ShowInfoPins *os_build_showinfo.BuildPins
	// Preview holds the pre-compilation show-info package preview for graph builds.
	Preview *os_build_showinfo.PreviewPlan
	// Order lists step names in deterministic topological order.
	Order []string
	// Steps maps step name to its StepPlan.
	Steps map[string]*StepPlan
	// Targets maps step name to the Forge Target passed to CreateJobWithTasks.
	Targets map[string]*forge_target.Target
}

// CheckFreshness verifies that the workspace revision and pinned input digest
// still match the frozen plan, returning ErrPlanStale on any edit.
func (p *Plan) CheckFreshness(workspaceRevision uint64, inputDigest string) error {
	if p == nil {
		return errors.Wrap(ErrInvalidSpec, "plan is nil")
	}
	if p.WorkspaceRevision != workspaceRevision {
		return errors.Wrapf(
			ErrPlanStale,
			"workspace advanced from revision %d to %d; replan required",
			p.WorkspaceRevision,
			workspaceRevision,
		)
	}
	if inputDigest != "" && p.InputDigest != inputDigest {
		return errors.Wrap(ErrPlanStale, "pinned inputs changed since plan froze; replan required")
	}
	return nil
}

// PlanWholeBuild freezes a 3-step whole-image Forge Sandbox plan (native solve
// running make show-info -> native make compile -> image assembly) bound to a
// digest-verified ToolRoot, pinned UnixFS inputs, and output_trees with
// ReuseOutputs enabled.
func PlanWholeBuild(
	spec *BuildSpec,
	runID string,
	childSpaceID string,
	materializedInputs map[string]*block.BlockRef,
) (*Plan, error) {
	// Validate spec, verify the declared ToolRoot digest on disk, and check IDs.
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if err := spec.ToolRoot.Verify(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(runID) == "" {
		return nil, errors.Wrap(ErrInvalidSpec, "run ID is required")
	}
	if strings.TrimSpace(childSpaceID) == "" {
		return nil, errors.Wrap(ErrInvalidSpec, "child space ID is required")
	}
	jobKey := "forge/job/os-build-" + sanitizeTaskLabel(runID)
	baseInputs, baseMounts, err := buildPinnedSandboxInputs(spec, materializedInputs)
	if err != nil {
		return nil, err
	}

	// Build the native solve step running real Buildroot/SkiffOS make show-info.
	jobs := effectiveBuildJobs(spec)
	makeTarget := effectiveMakeTarget(spec)
	solveCmd := spec.SolveEntrypoint
	if len(solveCmd) == 0 {
		solveCmd = []string{"/bin/sh", "-ec", nativeWholeSolveScript}
	}
	solveTarget, err := buildSandboxTarget(spec, sandboxStepParams{
		inputs:      baseInputs,
		inputMounts: baseMounts,
		outputTrees: []string{"resolved"},
		outputFiles: []string{"show-info.json", "solve.log"},
		entrypoint:  solveCmd,
		extraEnv: map[string]string{
			"SW_STEP":                 "solve",
			"SW_BOARD":                spec.Board,
			"SW_LAYERS":               strings.Join(spec.Layers, ","),
			"SW_SKIFFOS_REV":          spec.SkiffOSRevision,
			"SW_BUILDROOT_REV":        spec.BuildrootRevision,
			"SW_BUILDROOT_CFG_DIGEST": spec.BuildrootConfigDigest,
			"SW_LINUX_CFG_DIGEST":     spec.LinuxConfigDigest,
			"SW_REPRODUCIBLE":         strconv.FormatBool(spec.Reproducible),
			"SW_BUILD_ENV_DIGEST":     spec.BuildEnvDigest,
			"SW_RESOLVER_VERSION":     spec.ResolverVersion,
			"SW_CONTAINER_IMG_DIGEST": spec.ContainerImageDigest,
			"SW_TOOLROOT_DIGEST":      spec.ToolRoot.Digest,
			"SW_JLEVEL":               strconv.Itoa(jobs),
		},
	})
	if err != nil {
		return nil, errors.Wrap(err, "plan solve step")
	}

	// Build the native compile step wired from solve's resolved output tree.
	solveTaskKey := forge_job.NewJobTaskKey(jobKey, "solve")
	compileInputs := append(slices.Clone(baseInputs), taskOutputInput("resolved", solveTaskKey, "resolved"))
	compileMounts := maps.Clone(baseMounts)
	compileMounts["resolved"] = "/tmp/in/resolved"
	compileCmd := spec.CompileEntrypoint
	if len(compileCmd) == 0 {
		compileCmd = []string{"/bin/sh", "-ec", nativeWholeCompileScript}
	}
	compileTarget, err := buildSandboxTarget(spec, sandboxStepParams{
		inputs:      compileInputs,
		inputMounts: compileMounts,
		outputTrees: []string{"built"},
		outputFiles: []string{"build.log"},
		entrypoint:  compileCmd,
		extraEnv: map[string]string{
			"SW_STEP":                 "compile",
			"SW_BOARD":                spec.Board,
			"SW_BUILDROOT_CFG_DIGEST": spec.BuildrootConfigDigest,
			"SW_LINUX_CFG_DIGEST":     spec.LinuxConfigDigest,
			"SW_REPRODUCIBLE":         strconv.FormatBool(spec.Reproducible),
			"SW_TOOLROOT_DIGEST":      spec.ToolRoot.Digest,
			"SW_MAKE_TARGET":          makeTarget,
			"SW_JLEVEL":               strconv.Itoa(jobs),
		},
	})
	if err != nil {
		return nil, errors.Wrap(err, "plan compile step")
	}

	// Build the assemble step wired from solve and compile output trees.
	compileTaskKey := forge_job.NewJobTaskKey(jobKey, "compile")
	assembleInputs := append(
		slices.Clone(baseInputs),
		taskOutputInput("resolved", solveTaskKey, "resolved"),
		taskOutputInput("built", compileTaskKey, "built"),
	)
	assembleMounts := maps.Clone(baseMounts)
	assembleMounts["resolved"] = "/tmp/in/resolved"
	assembleMounts["built"] = "/tmp/in/built"

	// Configure the assembly sandbox command and encode its Forge Target.
	assembleCmd := spec.AssembleEntrypoint
	if len(assembleCmd) == 0 {
		assembleCmd = []string{"/bin/sh", "-ec", nativeWholeAssembleScript}
	}
	assembleTarget, err := buildSandboxTarget(spec, sandboxStepParams{
		inputs:      assembleInputs,
		inputMounts: assembleMounts,
		outputTrees: []string{"images"},
		outputFiles: []string{"manifest.json", "assemble.log"},
		entrypoint:  assembleCmd,
		extraEnv: map[string]string{
			"SW_STEP":            "assemble",
			"SW_BOARD":           spec.Board,
			"SW_REPRODUCIBLE":    strconv.FormatBool(spec.Reproducible),
			"SW_TOOLROOT_DIGEST": spec.ToolRoot.Digest,
		},
	})
	if err != nil {
		return nil, errors.Wrap(err, "plan assemble step")
	}

	// Freeze step metadata, targets, show-info pins, and deterministic PlanDigest.
	steps := map[string]*StepPlan{
		"solve": {
			Name:        "solve",
			Kind:        StepKindSolve,
			TaskKey:     solveTaskKey,
			OutputTrees: []string{"resolved"},
			OutputFiles: []string{"show-info.json", "solve.log"},
			Target:      solveTarget,
		},
		"compile": {
			Name:        "compile",
			Kind:        StepKindCompile,
			TaskKey:     compileTaskKey,
			DependsOn:   []string{"solve"},
			OutputTrees: []string{"built"},
			OutputFiles: []string{"build.log"},
			Target:      compileTarget,
		},
		"assemble": {
			Name:        "assemble",
			Kind:        StepKindAssemble,
			TaskKey:     forge_job.NewJobTaskKey(jobKey, "assemble"),
			DependsOn:   []string{"solve", "compile"},
			OutputTrees: []string{"images"},
			OutputFiles: []string{"manifest.json", "assemble.log"},
			Target:      assembleTarget,
		},
	}
	plan := &Plan{
		RunID:             runID,
		JobKey:            jobKey,
		Mode:              BuildModeWhole,
		WorkspaceKey:      spec.WorkspaceKey,
		WorkspaceRevision: spec.WorkspaceRevision,
		InputDigest:       spec.InputDigest(),
		ChildSpaceID:      childSpaceID,
		ToolRoot:          &ToolRoot{HostPath: spec.ToolRoot.HostPath, Digest: spec.ToolRoot.Digest},
		PrimaryOutputStep: "assemble",
		PrimaryOutputTree: "images",
		RequiredOutputs:   slices.Clone(spec.RequiredOutputs),
		RequiredImages:    slices.Clone(spec.RequiredImages),
		RequireShowInfo:   true,
		ShowInfoPins:      buildShowInfoPinsFromSpec(spec),
		Order:             []string{"solve", "compile", "assemble"},
		Steps:             steps,
		Targets: map[string]*forge_target.Target{
			"solve":    solveTarget,
			"compile":  compileTarget,
			"assemble": assembleTarget,
		},
	}
	plan.PlanDigest = computePlanDigest(plan)
	return plan, nil
}

// sandboxStepParams groups the Forge Target inputs, mounts, outputs, and
// command for one sandbox step.
type sandboxStepParams struct {
	// inputs lists Forge Target inputs wired into the Task.
	inputs []*forge_target.Input
	// inputMounts maps input names to read-only mount targets inside the sandbox.
	inputMounts map[string]string
	// outputTrees lists UnixFS directory outputs written under /tmp/out.
	outputTrees []string
	// outputFiles lists diagnostic scalar output files written under /tmp/out.
	outputFiles []string
	// entrypoint is the executable and arguments run inside the sandbox.
	entrypoint []string
	// extraEnv carries step-specific deterministic environment variables.
	extraEnv map[string]string
}

// buildSandboxTarget constructs a Forge Target targeting forge/lib/sandbox with
// an explicit non-root ToolRoot bound as "/", trusted Worker bwrap (never a
// caller-supplied BwrapPath), offline network isolation, private tmpfs scratch,
// declared output_trees, and ReuseOutputs enabled.
func buildSandboxTarget(spec *BuildSpec, p sandboxStepParams) (*forge_target.Target, error) {
	// Require a validated non-root ToolRoot and resolve isolation and resource bounds.
	if err := spec.ToolRoot.ValidatePath(); err != nil {
		return nil, err
	}
	floor := spec.IsolationFloor
	if floor == forge_sandbox.IsolationFloor_ISOLATION_FLOOR_UNKNOWN {
		floor = forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP
	}
	milliCPU := spec.MilliCPU
	if milliCPU == 0 {
		milliCPU = defaultMilliCPU
	}
	memBytes := spec.MemoryBytes
	if memBytes == 0 {
		memBytes = defaultMemoryBytes
	}

	// Build deterministic environment without leaking host variables.
	env := map[string]string{
		"PATH":              "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"LC_ALL":            "C",
		"SOURCE_DATE_EPOCH": "1700000000",
		"TMPDIR":            "/tmp/work",
	}
	for k, v := range spec.Env {
		env[k] = v
	}
	for k, v := range p.extraEnv {
		env[k] = v
	}

	// Bind the declared non-root ToolRoot explicitly (never nil / host "/") and
	// leave BwrapPath empty so only the Worker's trusted bwrap executes.
	sandboxSpec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{
					HostPath: spec.ToolRoot.HostPath,
				},
			},
		},
		IsolationFloor: floor,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
		},
		Entrypoint:  slices.Clone(p.entrypoint[:1]),
		Args:        slices.Clone(p.entrypoint[1:]),
		Env:         env,
		Workdir:     "/tmp",
		MilliCpu:    milliCPU,
		MemoryBytes: memBytes,
		Backend: &forge_sandbox.SandboxSpec_Bwrap{
			Bwrap: &forge_sandbox.BwrapBackendConfig{
				DieWithParent: true,
			},
		},
	}

	// Validate forge/lib/sandbox.Config before encoding it onto the Target.
	cfg := &forge_lib_sandbox.Config{
		Spec:        sandboxSpec,
		SpaceId:     spec.SpaceID,
		OutputDir:   "/tmp/out",
		Outputs:     slices.Clone(p.outputFiles),
		InputMounts: maps.Clone(p.inputMounts),
		OutputTrees: slices.Clone(p.outputTrees),
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	// Encode with canonical JSON (useJson=true) because MarshalProtoJSON sorts
	// map keys (Env, InputMounts) deterministically, whereas MarshalVT iterates
	// Go maps in random order and would break Forge's task reuse key hash.
	ctrlCfg, err := configset_proto.NewControllerConfig(configset.NewControllerConfig(1, cfg), true)
	if err != nil {
		return nil, errors.Wrap(err, "encode sandbox controller config")
	}

	// Declare every output tree, diagnostic output file, and exit_code on the Target.
	outNames := make([]string, 0, len(p.outputTrees)+len(p.outputFiles)+1)
	outNames = append(outNames, p.outputTrees...)
	outNames = append(outNames, p.outputFiles...)
	if !slices.Contains(outNames, "exit_code") {
		outNames = append(outNames, "exit_code")
	}
	slices.Sort(outNames)
	outputs := make([]*forge_target.Output, 0, len(outNames))
	for _, name := range outNames {
		outputs = append(outputs, &forge_target.Output{
			Name:       name,
			OutputType: forge_target.OutputType_OutputType_EXEC,
			ExecOutput: name,
		})
	}
	return &forge_target.Target{
		Inputs:  p.inputs,
		Outputs: outputs,
		Exec: &forge_target.Exec{
			Controller:   ctrlCfg,
			ReuseOutputs: true,
		},
	}, nil
}

// buildShowInfoPinsFromSpec constructs BuildPins from a BuildSpec for
// validating solve's show-info.json output.
func buildShowInfoPinsFromSpec(spec *BuildSpec) *os_build_showinfo.BuildPins {
	return &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   spec.CombinedConfigDigest(),
		BuildrootRevision:    spec.BuildrootRevision,
		SkiffOSRevision:      spec.SkiffOSRevision,
		ContainerImageDigest: spec.ToolRoot.Digest,
		BuildEnvDigest:       spec.BuildEnvDigest,
		ResolverVersion:      spec.ResolverVersion,
	}
}

// effectiveBuildJobs returns the bounded parallel job count for native make.
func effectiveBuildJobs(spec *BuildSpec) int {
	if spec.BuildJobs > 0 {
		return spec.BuildJobs
	}
	return defaultBuildJobs
}

// effectiveMakeTarget returns the declared native make target or "all".
func effectiveMakeTarget(spec *BuildSpec) string {
	if t := strings.TrimSpace(spec.MakeTarget); t != "" {
		return t
	}
	return "all"
}

// buildPinnedSandboxInputs builds inline BLOCK_REF Forge inputs and read-only
// sandbox mount mappings for every pinned input materialized in the child Space.
func buildPinnedSandboxInputs(
	spec *BuildSpec,
	materialized map[string]*block.BlockRef,
) ([]*forge_target.Input, map[string]string, error) {
	// Require a non-empty child Space BlockRef for every declared PinnedInput.
	inputs := make([]*forge_target.Input, 0, len(spec.Inputs))
	mounts := make(map[string]string, len(spec.Inputs))
	sortedSpecInputs := slices.Clone(spec.Inputs)
	slices.SortFunc(sortedSpecInputs, func(a, b PinnedInput) int {
		return strings.Compare(a.Name, b.Name)
	})
	for _, in := range sortedSpecInputs {
		ref := materialized[in.Name]
		if ref == nil || ref.GetEmpty() {
			return nil, nil, errors.Wrapf(ErrInvalidSpec, "materialized ref missing for input %q", in.Name)
		}
		inputs = append(inputs, &forge_target.Input{
			Name:      in.Name,
			InputType: forge_target.InputType_InputType_VALUE,
			Value:     forge_value.NewValueWithBlockRef(in.Name, ref),
		})
		mounts[in.Name] = in.EffectiveTarget()
	}
	return inputs, mounts, nil
}

// taskOutputInput wires an upstream Task's named output into a downstream Task.
func taskOutputInput(inputName, upstreamTaskKey, outputName string) *forge_target.Input {
	return &forge_target.Input{
		Name:      inputName,
		InputType: forge_target.InputType_InputType_TASK_OUTPUT,
		TaskOutput: &forge_target.InputTaskOutput{
			TaskKey:    upstreamTaskKey,
			OutputName: outputName,
		},
	}
}

// sanitizeTaskLabel normalizes a run or package identifier into a valid
// RFC-1123 lowercase DNS label for Forge Task and Job keys.
func sanitizeTaskLabel(raw string) string {
	// Keep lowercase ASCII alphanumerics and collapse separator runs into dashes.
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}

	// Trim boundary dashes and bound the label to 63 bytes.
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "step"
	}
	if len(out) > 63 {
		out = strings.TrimRight(out[:63], "-")
	}
	return out
}

// computePlanDigest computes a deterministic SHA-256 hex digest over the frozen
// plan inputs, tool root digest, step order, dependencies, and serialized Forge Targets.
func computePlanDigest(p *Plan) string {
	// Hash header metadata, pinned inputs, and tool root digest.
	h := sha256.New()
	trDigest := ""
	if p.ToolRoot != nil {
		trDigest = p.ToolRoot.Digest
	}
	_, _ = h.Write([]byte(
		string(p.Mode) + "\x00" +
			p.WorkspaceKey + "\x00" +
			strconv.FormatUint(p.WorkspaceRevision, 10) + "\x00" +
			p.InputDigest + "\x00" +
			trDigest + "\x00",
	))

	// Hash each step in topological order with its dependencies and Forge Target.
	for _, name := range p.Order {
		step := p.Steps[name]
		_, _ = h.Write([]byte("step=" + name + "|" + string(step.Kind) + "|" + step.ReuseKey + "\x00"))
		for _, dep := range step.DependsOn {
			_, _ = h.Write([]byte("dep=" + dep + "\x00"))
		}
		if step.Target != nil {
			if raw, err := step.Target.MarshalVT(); err == nil {
				_, _ = h.Write(raw)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// nativeWholeSolveScript invokes Buildroot's real make olddefconfig and make
// show-info against the pinned read-only Buildroot/SkiffOS source and config.
// Diagnostics are always written to declared output /tmp/out/solve.log and
// echoed to stderr on non-zero exit so failures never lose command logs.
const nativeWholeSolveScript = `set -eu
mkdir -p /tmp/work/out /tmp/work/dl /tmp/out/resolved
: > /tmp/out/solve.log
fail() {
  printf '%s\n' "$1" >> /tmp/out/solve.log
  cat /tmp/out/solve.log >&2
  exit 2
}
BR_DIR=""
if [ -f /tmp/in/buildroot/Makefile ]; then
  BR_DIR="/tmp/in/buildroot"
elif [ -f /tmp/in/skiffos/buildroot/Makefile ]; then
  BR_DIR="/tmp/in/skiffos/buildroot"
elif [ -f /opt/buildroot/Makefile ]; then
  BR_DIR="/opt/buildroot"
else
  fail "missing pinned Buildroot Makefile under /tmp/in/buildroot, /tmp/in/skiffos/buildroot, or /opt/buildroot"
fi
if [ -f /tmp/in/cfg/buildroot.config ]; then
  cp /tmp/in/cfg/buildroot.config /tmp/work/out/.config
elif [ -f /tmp/in/cfg/.config ]; then
  cp /tmp/in/cfg/.config /tmp/work/out/.config
else
  fail "missing pinned Buildroot config under /tmp/in/cfg"
fi
set --
if [ -f /tmp/in/cfg/linux.config ]; then
  cp /tmp/in/cfg/linux.config /tmp/work/linux.config
  cp /tmp/in/cfg/linux.config /tmp/out/resolved/linux.config
  set -- \
    BR2_LINUX_KERNEL_USE_DEFCONFIG= \
    BR2_LINUX_KERNEL_USE_ARCH_DEFAULT_CONFIG= \
    BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG=y \
    BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE=/tmp/work/linux.config
fi
DL_DIR="/tmp/work/dl"
if [ -d /tmp/in/dl ]; then
  DL_DIR="/tmp/in/dl"
fi
if ! make -C "$BR_DIR" O=/tmp/work/out BR2_DL_DIR="$DL_DIR" KCONFIG_NOTIMESTAMP=1 "$@" olddefconfig >> /tmp/out/solve.log 2>&1; then
  cat /tmp/out/solve.log >&2
  exit 2
fi
if ! make -C "$BR_DIR" O=/tmp/work/out BR2_DL_DIR="$DL_DIR" --no-print-directory "$@" show-info > /tmp/out/show-info.json 2>> /tmp/out/solve.log; then
  cat /tmp/out/solve.log >&2
  exit 2
fi
if [ ! -s /tmp/out/show-info.json ]; then
  fail "make show-info produced empty output"
fi
cp /tmp/work/out/.config /tmp/out/resolved/.config
cp /tmp/out/show-info.json /tmp/out/resolved/show-info.json
`

// nativeWholeCompileScript runs real offline Buildroot make against the pinned
// source, resolved .config, pinned linux.config (when present), and read-only
// download cache, then stages built image files into /tmp/out/built.
const nativeWholeCompileScript = `set -eu
mkdir -p /tmp/work/out /tmp/out/built
: > /tmp/out/build.log
fail() {
  printf '%s\n' "$1" >> /tmp/out/build.log
  cat /tmp/out/build.log >&2
  exit 2
}
BR_DIR=""
if [ -f /tmp/in/buildroot/Makefile ]; then
  BR_DIR="/tmp/in/buildroot"
elif [ -f /tmp/in/skiffos/buildroot/Makefile ]; then
  BR_DIR="/tmp/in/skiffos/buildroot"
elif [ -f /opt/buildroot/Makefile ]; then
  BR_DIR="/opt/buildroot"
else
  fail "missing pinned Buildroot Makefile under /tmp/in/buildroot, /tmp/in/skiffos/buildroot, or /opt/buildroot"
fi
if [ ! -f /tmp/in/resolved/.config ]; then
  fail "missing resolved Buildroot config under /tmp/in/resolved/.config"
fi
cp /tmp/in/resolved/.config /tmp/work/out/.config
set --
if [ -f /tmp/in/resolved/linux.config ]; then
  cp /tmp/in/resolved/linux.config /tmp/work/linux.config
  set -- \
    BR2_LINUX_KERNEL_USE_DEFCONFIG= \
    BR2_LINUX_KERNEL_USE_ARCH_DEFAULT_CONFIG= \
    BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG=y \
    BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE=/tmp/work/linux.config
elif [ -f /tmp/in/cfg/linux.config ]; then
  cp /tmp/in/cfg/linux.config /tmp/work/linux.config
  set -- \
    BR2_LINUX_KERNEL_USE_DEFCONFIG= \
    BR2_LINUX_KERNEL_USE_ARCH_DEFAULT_CONFIG= \
    BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG=y \
    BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE=/tmp/work/linux.config
fi
DL_DIR="/tmp/work/dl"
mkdir -p "$DL_DIR"
if [ -d /tmp/in/dl ]; then
  DL_DIR="/tmp/in/dl"
fi
TARGET="${SW_MAKE_TARGET:-all}"
JLEVEL="${SW_JLEVEL:-4}"
if ! make -C "$BR_DIR" O=/tmp/work/out \
  BR2_DL_DIR="$DL_DIR" \
  BR2_JLEVEL="$JLEVEL" \
  BR2_REPRODUCIBLE=y \
  SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-1700000000}" \
  "$@" \
  "$TARGET" >> /tmp/out/build.log 2>&1; then
  cat /tmp/out/build.log >&2
  exit 2
fi
if [ ! -d /tmp/work/out/images ]; then
  fail "native make $TARGET produced no images directory"
fi
copied=0
for f in /tmp/work/out/images/*; do
  if [ -f "$f" ] && [ ! -L "$f" ]; then
    cp "$f" /tmp/out/built/
    copied=$((copied + 1))
  fi
done
if [ "$copied" -eq 0 ]; then
  fail "native make $TARGET produced no regular image files"
fi
`

// nativeWholeAssembleScript stages verified compiled image artifacts into
// /tmp/out/images, computes SHA-256 digests, and fails closed if empty.
const nativeWholeAssembleScript = `set -eu
mkdir -p /tmp/work /tmp/out/images
: > /tmp/out/assemble.log
fail() {
  printf '%s\n' "$1" >> /tmp/out/assemble.log
  cat /tmp/out/assemble.log >&2
  exit 2
}
copied=0
for f in /tmp/in/built/*; do
  if [ -f "$f" ] && [ ! -L "$f" ]; then
    cp "$f" /tmp/out/images/
    copied=$((copied + 1))
  fi
done
if [ "$copied" -eq 0 ]; then
  fail "assemble received no compiled image artifacts from /tmp/in/built"
fi
(cd /tmp/out/images && sha256sum * > /tmp/work/sha256sums.txt)
cp /tmp/work/sha256sums.txt /tmp/out/images/SHA256SUMS
printf '{"board":"%s","artifact_count":%d}\n' "$SW_BOARD" "$copied" > /tmp/out/images/manifest.json
cp /tmp/out/images/manifest.json /tmp/out/manifest.json
printf 'assembled %d image artifacts\n' "$copied" >> /tmp/out/assemble.log
`
