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
	forge_value "github.com/s4wave/spacewave/forge/value"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// GraphPlanOptions configures per-package Forge graph synthesis from a parsed
// Buildroot make show-info graph.
type GraphPlanOptions struct {
	// RequestedPackages lists user-requested top-level packages for WhyNeeded paths.
	RequestedPackages []string
	// Hooks lists optional external post-build or post-image assembly steps.
	Hooks []os_build_showinfo.AssemblyStep
	// SkipBaseInputsForPackages optionally omits named spec.Inputs (for example,
	// "cfg", "dl", or "skiffos") from package steps when replaced by per-package
	// scoped inputs in PackageInputs so unrelated edits preserve Forge reuse.
	SkipBaseInputsForPackages map[string]struct{}
	// PackageInputs optionally supplies per-package pinned inputs (for example,
	// a filtered per-package .config or package-scoped dl/fragment tree).
	PackageInputs map[string][]PinnedInput
	// PackageMaterialized holds child Space BlockRefs for PackageInputs keyed by
	// package name and input name.
	PackageMaterialized map[string]map[string]*block.BlockRef
	// SkipBaseInputsForAssemble optionally omits named spec.Inputs from the
	// assembly step when replaced by AssembleInputs.
	SkipBaseInputsForAssemble map[string]struct{}
	// AssembleInputs optionally supplies assembly-only pinned inputs (for
	// example, full board .config, overlays, and post-build/post-image hooks).
	AssembleInputs []PinnedInput
	// AssembleMaterialized holds child Space BlockRefs for AssembleInputs.
	AssembleMaterialized map[string]*block.BlockRef
	// ToolRootVerifier optionally caches verified ToolRoot metadata fingerprints
	// across repeated PlanGraphBuild calls to avoid unbounded multi-GB rereads.
	ToolRootVerifier *ToolRootVerifier
	// ConfigPinsAuthoritative indicates that graph.Pins was partitioned with
	// BuildConfigPins so SW_GLOBAL_CFG_DIGEST, SW_PKG_INPUT_DIGEST, and
	// SW_PKG_REUSE_KEY authoritatively cover .config inputs. When true, package
	// tasks receive the full unmodified Buildroot .config while setting
	// ReuseIgnoreInputs=["cfg"] so removing or editing an unrelated package does
	// not defeat Forge zero-pass reuse on unaffected packages. Assembly never
	// ignores "cfg".
	ConfigPinsAuthoritative bool
}

// PlanGraphBuild freezes a per-package Forge Sandbox plan from graph, verifying
// spec.ToolRoot (via opts.ToolRootVerifier when provided), attaching its
// pre-compilation PreviewPlan, and wiring each package's direct and transitive
// predecessors as read-only UnixFS TASK_OUTPUT mounts followed by ordered image
// assembly.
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
	// Validate spec and verify the declared ToolRoot digest without unbounded rereads.
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if err := opts.ToolRootVerifier.Verify(spec.ToolRoot); err != nil {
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
	pkgBaseInputs, pkgBaseMounts := filterBaseSandboxInputs(baseInputs, baseMounts, opts.SkipBaseInputsForPackages)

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

	// Synthesize one offline Forge Sandbox Task per enabled package with direct
	// deps mounted at /tmp/in/deps/<pkg>, transitive-only ancestors mounted at
	// /tmp/in/ancestors/<pkg>, and ReuseOutputs enabled.
	for _, pkgName := range graph.Order {
		node := graph.Nodes[pkgName]
		stepName := stepNames[pkgName]
		taskKey := forge_job.NewJobTaskKey(jobKey, stepName)
		pkgInputs := slices.Clone(pkgBaseInputs)
		pkgMounts := maps.Clone(pkgBaseMounts)
		if extraIns := opts.PackageInputs[pkgName]; len(extraIns) > 0 {
			var appendErr error
			pkgInputs, pkgMounts, appendErr = appendScopedSandboxInputs(
				pkgInputs,
				pkgMounts,
				extraIns,
				opts.PackageMaterialized[pkgName],
			)
			if appendErr != nil {
				return nil, errors.Wrapf(appendErr, "package %q scoped inputs", pkgName)
			}
		}

		// Wire direct dependencies under /tmp/in/deps and transitive ancestors under /tmp/in/ancestors.
		directSet := make(map[string]struct{}, len(node.Dependencies))
		depStepNames := make([]string, 0, len(node.Dependencies))
		for _, depPkg := range node.Dependencies {
			directSet[depPkg] = struct{}{}
			depStep := stepNames[depPkg]
			depStepNames = append(depStepNames, depStep)
			inName := "dep-" + depStep
			pkgInputs = append(pkgInputs, taskOutputInput(inName, forge_job.NewJobTaskKey(jobKey, depStep), "pkg"))
			pkgMounts[inName] = "/tmp/in/deps/" + depPkg
		}
		transitiveDeps := TransitivePredecessors(graph, pkgName)
		for _, ancPkg := range transitiveDeps {
			if _, isDirect := directSet[ancPkg]; isDirect {
				continue
			}
			ancStep := stepNames[ancPkg]
			inName := "anc-" + ancStep
			pkgInputs = append(pkgInputs, taskOutputInput(inName, forge_job.NewJobTaskKey(jobKey, ancStep), "pkg"))
			pkgMounts[inName] = "/tmp/in/ancestors/" + ancPkg
		}

		// Encode the package sandbox Target with deterministic env and Buildroot metadata.
		extraEnv := map[string]string{
			"HOME":                   "/tmp/out/.work/home",
			"TMPDIR":                 "/tmp/out/.work",
			"USER":                   "spacewave",
			"TERM":                   "dumb",
			"BR2_CCACHE_DIR":         "/tmp/out/.work/ccache",
			"SW_STEP":                "package",
			"SW_PKG_NAME":            node.Name,
			"SW_PKG_TYPE":            node.Type,
			"SW_PKG_VERSION":         node.Version,
			"SW_PKG_VIRTUAL":         strconv.FormatBool(node.Virtual),
			"SW_PKG_STAMP_DIR":       node.StampDir,
			"SW_PKG_INSTALL_IMAGES":  strconv.FormatBool(node.InstallImages),
			"SW_PKG_REUSE_KEY":       node.ReuseKey,
			"SW_PKG_DEPS":            strings.Join(node.Dependencies, ","),
			"SW_PKG_TRANSITIVE_DEPS": strings.Join(transitiveDeps, ","),
			"SW_GLOBAL_CFG_DIGEST":   graph.Pins.GlobalConfigDigest,
			"SW_BUILD_ENV_DIGEST":    graph.Pins.BuildEnvDigest,
			"SW_PKG_INPUT_DIGEST":    node.InputDigest(graph.Pins),
			"SW_TOOLROOT_DIGEST":     spec.ToolRoot.Digest,
			"SW_BOARD":               spec.Board,
			"SW_REPRODUCIBLE":        strconv.FormatBool(spec.Reproducible),
			"SW_JLEVEL":              strconv.Itoa(jobs),
		}
		if pkgName == "linux" {
			if spec.LinuxConfigDigest != "" {
				extraEnv["SW_LINUX_CFG_DIGEST"] = spec.LinuxConfigDigest
			}
			if spec.LinuxRevision != "" {
				extraEnv["SW_LINUX_REVISION"] = spec.LinuxRevision
			}
		}
		target, err := buildSandboxTarget(spec, sandboxStepParams{
			inputs:      pkgInputs,
			inputMounts: pkgMounts,
			outputTrees: []string{"pkg"},
			outputFiles: []string{"pkg.log"},
			entrypoint:  pkgCmd,
			extraEnv:    extraEnv,
		})
		if err != nil {
			return nil, errors.Wrapf(err, "plan package step %q", pkgName)
		}
		if opts.ConfigPinsAuthoritative {
			target.Exec.ReuseIgnoreInputs = []string{"cfg"}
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
	assembleInputs, assembleMounts := filterBaseSandboxInputs(baseInputs, baseMounts, opts.SkipBaseInputsForAssemble)
	if len(opts.AssembleInputs) > 0 {
		var appendErr error
		assembleInputs, assembleMounts, appendErr = appendScopedSandboxInputs(
			assembleInputs,
			assembleMounts,
			opts.AssembleInputs,
			opts.AssembleMaterialized,
		)
		if appendErr != nil {
			return nil, errors.Wrap(appendErr, "assemble scoped inputs")
		}
	}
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
			"HOME":               "/tmp/out/.work/home",
			"TMPDIR":             "/tmp/out/.work",
			"USER":               "spacewave",
			"TERM":               "dumb",
			"BR2_CCACHE_DIR":     "/tmp/out/.work/ccache",
			"SW_STEP":            "assemble",
			"SW_BOARD":           spec.Board,
			"SW_PKG_ORDER":       strings.Join(graph.Order, ","),
			"SW_GRAPH_DIGEST":    graph.GraphDigest,
			"SW_TOOLROOT_DIGEST": spec.ToolRoot.Digest,
			"SW_REPRODUCIBLE":    strconv.FormatBool(spec.Reproducible),
			"SW_JLEVEL":          strconv.Itoa(jobs),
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

// AssignPackageStepNames maps every Buildroot package name to its unique, valid
// RFC-1123 lowercase DNS label for Forge Task naming.
func AssignPackageStepNames(pkgOrder []string) map[string]string {
	return assignPackageStepNames(pkgOrder)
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

// filterBaseSandboxInputs returns cloned base inputs and mounts with any names
// listed in skip omitted so scoped per-package or assembly inputs can replace them.
func filterBaseSandboxInputs(
	baseInputs []*forge_target.Input,
	baseMounts map[string]string,
	skip map[string]struct{},
) ([]*forge_target.Input, map[string]string) {
	// Fast path when no base inputs are skipped.
	if len(skip) == 0 {
		return slices.Clone(baseInputs), maps.Clone(baseMounts)
	}

	// Copy only inputs and mount entries not present in skip.
	inputs := make([]*forge_target.Input, 0, len(baseInputs))
	for _, in := range baseInputs {
		if _, omit := skip[in.GetName()]; omit {
			continue
		}
		inputs = append(inputs, in)
	}
	mounts := make(map[string]string, len(baseMounts))
	for name, target := range baseMounts {
		if _, omit := skip[name]; omit {
			continue
		}
		mounts[name] = target
	}
	return inputs, mounts
}

// appendScopedSandboxInputs appends sorted scoped PinnedInputs using refs into
// inputs and mounts, failing closed on missing refs or duplicate input names.
func appendScopedSandboxInputs(
	inputs []*forge_target.Input,
	mounts map[string]string,
	scoped []PinnedInput,
	refs map[string]*block.BlockRef,
) ([]*forge_target.Input, map[string]string, error) {
	// Sort scoped inputs by name so generated Targets remain canonical.
	sorted := slices.Clone(scoped)
	slices.SortFunc(sorted, func(a, b PinnedInput) int {
		return strings.Compare(a.Name, b.Name)
	})
	for _, in := range sorted {
		if _, dup := mounts[in.Name]; dup {
			return nil, nil, errors.Wrapf(ErrInvalidSpec, "duplicate scoped input %q", in.Name)
		}
		ref := refs[in.Name]
		if ref == nil || ref.GetEmpty() {
			ref = in.RootRef
		}
		if ref == nil || ref.GetEmpty() {
			return nil, nil, errors.Wrapf(ErrInvalidSpec, "materialized ref missing for scoped input %q", in.Name)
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
