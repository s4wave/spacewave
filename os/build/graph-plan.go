package os_build

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_target "github.com/s4wave/spacewave/forge/target"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// GraphPlanOptions configures per-package Forge graph synthesis from a parsed
// Buildroot make show-info graph.
type GraphPlanOptions struct {
	// RequestedPackages lists user-requested top-level packages for WhyNeeded paths.
	RequestedPackages []string
	// Hooks lists optional external post-build or post-image assembly steps.
	Hooks []os_build_showinfo.AssemblyStep
}

// PlanGraphBuild freezes a per-package Forge Sandbox plan from graph, verifying
// spec.ToolRoot, attaching its pre-compilation PreviewPlan, and wiring each
// package's predecessors as read-only UnixFS TASK_OUTPUT mounts followed by
// ordered image assembly.
func PlanGraphBuild(
	spec *BuildSpec,
	runID string,
	childSpaceID string,
	materializedInputs map[string]*block.BlockRef,
	graph *os_build_showinfo.PackageGraph,
	prev *os_build_showinfo.PackageGraph,
	cache map[string]os_build_showinfo.CachedArtifact,
	opts GraphPlanOptions,
) (*Plan, error) {
	// Validate spec and verify the declared ToolRoot digest on disk.
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if err := spec.ToolRoot.Verify(); err != nil {
		return nil, err
	}

	// Validate graph, run IDs, preview plan, and materialized inputs.
	if graph == nil || len(graph.Order) == 0 {
		return nil, os_build_showinfo.ErrEmptyGraph
	}
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(childSpaceID) == "" {
		return nil, errors.Wrap(ErrInvalidSpec, "run ID and child space ID are required")
	}
	preview, err := os_build_showinfo.BuildPreview(graph, prev, cache, opts.RequestedPackages, opts.Hooks)
	if err != nil {
		return nil, errors.Wrap(err, "build show-info preview")
	}
	jobKey := "forge/job/os-graph-" + sanitizeTaskLabel(runID)
	baseInputs, baseMounts, err := buildPinnedSandboxInputs(spec, materializedInputs)
	if err != nil {
		return nil, err
	}

	// Assign unique RFC-1123 Forge Task names for every enabled package in graph.Order.
	jobs := effectiveBuildJobs(spec)
	stepNames := assignPackageStepNames(graph.Order)
	steps := make(map[string]*StepPlan, len(graph.Order)+1)
	targets := make(map[string]*forge_target.Target, len(graph.Order)+1)
	order := make([]string, 0, len(graph.Order)+1)
	pkgCmd := spec.PackageEntrypoint
	if len(pkgCmd) == 0 {
		pkgCmd = []string{"/bin/sh", "-ec", nativePackageBuildScript}
	}

	// Synthesize one offline Forge Sandbox Task per enabled package with read-only
	// predecessor output mounts and ReuseOutputs enabled.
	for _, pkgName := range graph.Order {
		node := graph.Nodes[pkgName]
		stepName := stepNames[pkgName]
		taskKey := forge_job.NewJobTaskKey(jobKey, stepName)
		pkgInputs := slices.Clone(baseInputs)
		pkgMounts := maps.Clone(baseMounts)
		depStepNames := make([]string, 0, len(node.Dependencies))
		for _, depPkg := range node.Dependencies {
			depStep := stepNames[depPkg]
			depStepNames = append(depStepNames, depStep)
			inName := "dep-" + depStep
			pkgInputs = append(pkgInputs, taskOutputInput(inName, forge_job.NewJobTaskKey(jobKey, depStep), "pkg"))
			pkgMounts[inName] = "/tmp/in/deps/" + depPkg
		}
		target, err := buildSandboxTarget(spec, sandboxStepParams{
			inputs:      pkgInputs,
			inputMounts: pkgMounts,
			outputTrees: []string{"pkg"},
			outputFiles: []string{"pkg.log"},
			entrypoint:  pkgCmd,
			extraEnv: map[string]string{
				"SW_STEP":              "package",
				"SW_PKG_NAME":          node.Name,
				"SW_PKG_TYPE":          node.Type,
				"SW_PKG_VERSION":       node.Version,
				"SW_PKG_VIRTUAL":       strconv.FormatBool(node.Virtual),
				"SW_PKG_REUSE_KEY":     node.ReuseKey,
				"SW_PKG_DEPS":          strings.Join(node.Dependencies, ","),
				"SW_GLOBAL_CFG_DIGEST": graph.Pins.GlobalConfigDigest,
				"SW_BUILD_ENV_DIGEST":  graph.Pins.BuildEnvDigest,
				"SW_PKG_INPUT_DIGEST":  node.InputDigest(graph.Pins),
				"SW_TOOLROOT_DIGEST":   spec.ToolRoot.Digest,
				"SW_BOARD":             spec.Board,
				"SW_REPRODUCIBLE":      strconv.FormatBool(spec.Reproducible),
				"SW_JLEVEL":            strconv.Itoa(jobs),
			},
		})
		if err != nil {
			return nil, errors.Wrapf(err, "plan package step %q", pkgName)
		}
		steps[stepName] = &StepPlan{
			Name:        stepName,
			Kind:        StepKindPackage,
			PackageName: pkgName,
			TaskKey:     taskKey,
			DependsOn:   depStepNames,
			OutputTrees: []string{"pkg"},
			OutputFiles: []string{"pkg.log"},
			ReuseKey:    node.ReuseKey,
			Target:      target,
		}
		targets[stepName] = target
		order = append(order, stepName)
	}

	// Synthesize the assembly step wired solely from the currently enabled packages
	// in topological order so removed packages vanish from the assembled image.
	assembleInputs := slices.Clone(baseInputs)
	assembleMounts := maps.Clone(baseMounts)
	assembleDeps := make([]string, 0, len(graph.Order))
	for i, pkgName := range graph.Order {
		stepName := stepNames[pkgName]
		assembleDeps = append(assembleDeps, stepName)
		inName := "pkg-" + strconv.Itoa(i) + "-" + stepName
		assembleInputs = append(assembleInputs, taskOutputInput(inName, forge_job.NewJobTaskKey(jobKey, stepName), "pkg"))
		assembleMounts[inName] = "/tmp/in/pkgs/" + strconv.Itoa(i) + "-" + pkgName
	}
	assembleCmd := spec.AssembleEntrypoint
	if len(assembleCmd) == 0 {
		assembleCmd = []string{"/bin/sh", "-ec", nativeGraphAssembleScript}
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
			"SW_PKG_ORDER":       strings.Join(graph.Order, ","),
			"SW_GRAPH_DIGEST":    graph.GraphDigest,
			"SW_TOOLROOT_DIGEST": spec.ToolRoot.Digest,
			"SW_REPRODUCIBLE":    strconv.FormatBool(spec.Reproducible),
		},
	})
	if err != nil {
		return nil, errors.Wrap(err, "plan graph assemble step")
	}

	// Attach the assembly step, ToolRoot, PreviewPlan, and deterministic PlanDigest.
	steps["assemble"] = &StepPlan{
		Name:        "assemble",
		Kind:        StepKindAssemble,
		TaskKey:     forge_job.NewJobTaskKey(jobKey, "assemble"),
		DependsOn:   assembleDeps,
		OutputTrees: []string{"images"},
		OutputFiles: []string{"manifest.json", "assemble.log"},
		ReuseKey:    graph.GraphDigest,
		Target:      assembleTarget,
	}
	targets["assemble"] = assembleTarget
	order = append(order, "assemble")
	plan := &Plan{
		RunID:             runID,
		JobKey:            jobKey,
		Mode:              BuildModeGraph,
		WorkspaceKey:      spec.WorkspaceKey,
		WorkspaceRevision: spec.WorkspaceRevision,
		InputDigest:       spec.InputDigest(),
		ChildSpaceID:      childSpaceID,
		ToolRoot:          &ToolRoot{HostPath: spec.ToolRoot.HostPath, Digest: spec.ToolRoot.Digest},
		PrimaryOutputStep: "assemble",
		PrimaryOutputTree: "images",
		RequiredOutputs:   slices.Clone(spec.RequiredOutputs),
		RequiredImages:    slices.Clone(spec.RequiredImages),
		Preview:           preview,
		Order:             order,
		Steps:             steps,
		Targets:           targets,
	}
	plan.PlanDigest = computePlanDigest(plan)
	return plan, nil
}

// AuditGraphRun checks actual Forge Task execution in snap against plan.Preview
// using os_build_showinfo.VerifyExecutionAgainstPreview.
func AuditGraphRun(plan *Plan, snap *RunSnapshot) (*os_build_showinfo.ExecutionAudit, error) {
	// Require a graph Plan with PreviewPlan and a non-nil RunSnapshot.
	if plan == nil || plan.Preview == nil || snap == nil {
		return nil, errors.Wrap(ErrInvalidSpec, "graph plan preview and run snapshot are required")
	}

	// Translate each package TaskSnapshot into an ActualPackageExecution record.
	actual := make([]os_build_showinfo.ActualPackageExecution, 0, len(plan.Preview.Nodes))
	var assembledPackages []string
	for _, stepName := range plan.Order {
		step := plan.Steps[stepName]
		if step.Kind == StepKindAssemble {
			for _, depStep := range step.DependsOn {
				if dep := plan.Steps[depStep]; dep != nil && dep.PackageName != "" {
					assembledPackages = append(assembledPackages, dep.PackageName)
				}
			}
			continue
		}
		if step.Kind != StepKindPackage {
			continue
		}
		tsSnap := snap.Tasks[stepName]
		if tsSnap == nil {
			continue
		}
		cached := tsSnap.CachedFromTask != ""
		compiled := tsSnap.PassCount > 0
		outDigest := ""
		if art := snap.Artifacts[artifactKey(stepName, "pkg")]; art != nil {
			outDigest = art.Digest
		}
		actual = append(actual, os_build_showinfo.ActualPackageExecution{
			Name:         step.PackageName,
			ReuseKey:     step.ReuseKey,
			Compiled:     compiled,
			Cached:       cached,
			Passes:       tsSnap.PassCount,
			OutputDigest: outDigest,
		})
	}
	return os_build_showinfo.VerifyExecutionAgainstPreview(plan.Preview, actual, assembledPackages)
}

// assignPackageStepNames maps every Buildroot package name to a unique, valid
// RFC-1123 lowercase DNS label for Forge Task naming.
func assignPackageStepNames(pkgOrder []string) map[string]string {
	// Sanitize each name and append a short hash suffix on label collisions.
	out := make(map[string]string, len(pkgOrder))
	used := make(map[string]struct{}, len(pkgOrder))
	for _, pkg := range pkgOrder {
		candidate := "pkg-" + sanitizeTaskLabel(pkg)
		if _, dup := used[candidate]; dup || len(candidate) > 63 {
			sum := sha256.Sum256([]byte(pkg))
			suffix := hex.EncodeToString(sum[:4])
			prefix := candidate
			if len(prefix) > 54 {
				prefix = strings.TrimRight(prefix[:54], "-")
			}
			candidate = prefix + "-" + suffix
		}
		used[candidate] = struct{}{}
		out[pkg] = candidate
	}
	return out
}

// nativePackageBuildScript runs real offline Buildroot per-package compilation
// (BR2_PER_PACKAGE_DIRECTORIES=y) using read-only predecessor archives mounted
// under /tmp/in/deps and private writable scratch under /tmp/work/out.
const nativePackageBuildScript = `set -eu
mkdir -p /tmp/work/out/per-package /tmp/out/pkg
: > /tmp/out/pkg.log
fail() {
  printf '%s\n' "$1" >> /tmp/out/pkg.log
  cat /tmp/out/pkg.log >&2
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
if [ -d /tmp/in/deps ]; then
  for depdir in /tmp/in/deps/*; do
    [ -d "$depdir" ] || continue
    dep=$(basename "$depdir")
    mkdir -p "/tmp/work/out/per-package/$dep"
    if [ -f "$depdir/per-package.tar" ]; then
      tar -xf "$depdir/per-package.tar" -C "/tmp/work/out/per-package/$dep"
    fi
  done
fi
DL_DIR="/tmp/work/dl"
mkdir -p "$DL_DIR"
if [ -d /tmp/in/dl ]; then
  DL_DIR="/tmp/in/dl"
fi
if ! make -C "$BR_DIR" O=/tmp/work/out \
  BR2_PER_PACKAGE_DIRECTORIES=y \
  BR2_DL_DIR="$DL_DIR" \
  BR2_JLEVEL="${SW_JLEVEL:-4}" \
  BR2_REPRODUCIBLE=y \
  SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-1700000000}" \
  "$@" \
  "$SW_PKG_NAME" >> /tmp/out/pkg.log 2>&1; then
  cat /tmp/out/pkg.log >&2
  exit 2
fi
if [ -d "/tmp/work/out/per-package/$SW_PKG_NAME" ]; then
  tar --sort=name --mtime="@${SOURCE_DATE_EPOCH:-1700000000}" --owner=0 --group=0 --numeric-owner \
    -cf /tmp/out/pkg/per-package.tar -C "/tmp/work/out/per-package/$SW_PKG_NAME" .
fi
if [ -d /tmp/work/out/images ]; then
  for f in /tmp/work/out/images/*; do
    if [ -f "$f" ] && [ ! -L "$f" ]; then
      cp "$f" /tmp/out/pkg/
    fi
  done
fi
if [ -z "$(ls -A /tmp/out/pkg)" ]; then
  fail "native package build $SW_PKG_NAME produced no artifacts"
fi
`

// nativeGraphAssembleScript merges per-package outputs in declared topological
// order into /tmp/out/images and fails closed when no real outputs are present.
const nativeGraphAssembleScript = `set -eu
mkdir -p /tmp/work/merged /tmp/out/images
: > /tmp/out/assemble.log
fail() {
  printf '%s\n' "$1" >> /tmp/out/assemble.log
  cat /tmp/out/assemble.log >&2
  exit 2
}
merged=0
if [ -d /tmp/in/pkgs ]; then
  for d in $(ls /tmp/in/pkgs | sort -V); do
    pkgdir="/tmp/in/pkgs/$d"
    if [ -f "$pkgdir/per-package.tar" ]; then
      tar -xf "$pkgdir/per-package.tar" -C /tmp/work/merged
      merged=$((merged + 1))
    fi
    for f in "$pkgdir"/*; do
      [ -f "$f" ] && [ ! -L "$f" ] || continue
      base=$(basename "$f")
      [ "$base" = "per-package.tar" ] && continue
      cp "$f" "/tmp/out/images/$base"
      merged=$((merged + 1))
    done
  done
fi
if [ "$merged" -eq 0 ]; then
  fail "graph assembly received no package artifacts"
fi
if [ -d /tmp/work/merged/target ] && [ -n "$(ls -A /tmp/work/merged/target)" ]; then
  tar --sort=name --mtime="@${SOURCE_DATE_EPOCH:-1700000000}" --owner=0 --group=0 --numeric-owner \
    -cf /tmp/out/images/rootfs.tar -C /tmp/work/merged/target .
fi
printf '{"board":"%s","graph_digest":"%s","packages":"%s"}\n' \
  "$SW_BOARD" "$SW_GRAPH_DIGEST" "$SW_PKG_ORDER" > /tmp/out/images/manifest.json
cp /tmp/out/images/manifest.json /tmp/out/manifest.json
printf 'assembled %d package outputs\n' "$merged" >> /tmp/out/assemble.log
`
