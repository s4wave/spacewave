package os_build_service

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

const (
	// maxVerifiedCacheEntries bounds the in-memory per-Space package cache index.
	maxVerifiedCacheEntries = 4096
	// maxPersistedCacheHydrateRuns bounds how many recent succeeded operations
	// are inspected to recover verified package outputs after a daemon restart.
	maxPersistedCacheHydrateRuns = 3
)

// verifiedPackageCacheEntry records one verified package output produced by a
// GraphAuditVerified, OutputsVerified terminal run owned by this Service's
// parent Space.
type verifiedPackageCacheEntry struct {
	// ReuseKey is the authoritative show-info package reuse key.
	ReuseKey string
	// PackageName is the Buildroot package name.
	PackageName string
	// StepName is the Forge step name from Plan.Order.
	StepName string
	// RunID is the producing verified run ID.
	RunID string
	// ChildSpaceID is the preserved child Space holding the verified output.
	ChildSpaceID string
	// TaskKey is the producing Forge Task object key inside ChildSpaceID.
	TaskKey string
	// OutputRootRef is the marshaled BlockRef of the verified pkg UnixFS tree.
	OutputRootRef string
	// OutputDigest is the verified TreeManifest SHA-256 digest of pkg.
	OutputDigest string
}

// openedCacheSource holds one verified source child Space mount opened during
// cross-run cache seeding.
type openedCacheSource struct {
	child   *os_build.ChildSpace
	release func()
	rec     *BuildRunRecord
	valid   bool
}

// recordVerifiedCache indexes verified package and assembly outputs from a
// completed, OutputsVerified, GraphAuditVerified graph run under this Service's
// parent Space so subsequent runs can verify and seed them into fresh child Spaces.
func (s *Service) recordVerifiedCache(run *managedRun, rawSnap *os_build.RunSnapshot) {
	// Skip non-graph or unverified runs before touching the cache index.
	if run == nil || run.graph == nil || run.plan == nil || rawSnap == nil || !rawSnap.OutputsVerified {
		return
	}
	if run.plan.Mode != os_build.BuildModeGraph {
		return
	}
	childSpaceID := strings.TrimSpace(run.plan.ChildSpaceID)
	if childSpaceID == "" {
		return
	}

	// Collect verified package entries using exact StepPlan names.
	pkgEntries := make([]verifiedPackageCacheEntry, 0, len(run.plan.Order))
	for _, stepName := range run.plan.Order {
		step := run.plan.Steps[stepName]
		if step == nil || step.Kind != os_build.StepKindPackage || step.ReuseKey == "" {
			continue
		}
		ts := rawSnap.Tasks[stepName]
		if ts == nil {
			continue
		}
		ref := ts.OutputRefs["pkg"]
		art := rawSnap.Artifacts[stepName+"/pkg"]
		if ref == nil || ref.GetEmpty() || art == nil || strings.TrimSpace(art.Digest) == "" {
			continue
		}
		pkgEntries = append(pkgEntries, verifiedPackageCacheEntry{
			ReuseKey:      step.ReuseKey,
			PackageName:   step.PackageName,
			StepName:      stepName,
			RunID:         run.runID,
			ChildSpaceID:  childSpaceID,
			TaskKey:       ts.TaskKey,
			OutputRootRef: ref.MarshalString(),
			OutputDigest:  art.Digest,
		})
	}

	// Commit verified entries under write lock with bounded cache retention.
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.verifiedCache)+len(pkgEntries) > maxVerifiedCacheEntries {
		clear(s.verifiedCache)
	}
	for _, entry := range pkgEntries {
		s.verifiedCache[entry.ReuseKey] = entry
	}
}

// recordCompletedCanceledPackages verifies and indexes individual package
// outputs that finished cleanly before a graph run was canceled.
func (s *Service) recordCompletedCanceledPackages(
	ctx context.Context,
	childWS world.WorldState,
	run *managedRun,
	rawSnap *os_build.RunSnapshot,
) {
	// Skip non-graph runs, missing child state, or non-canceled snapshots.
	if ctx == nil || childWS == nil || run == nil || run.plan == nil || rawSnap == nil {
		return
	}
	if run.plan.Mode != os_build.BuildModeGraph || rawSnap.Phase != os_build.PhaseCanceled {
		return
	}
	childSpaceID := strings.TrimSpace(run.plan.ChildSpaceID)
	if childSpaceID == "" {
		return
	}

	// Verify each completed, non-failed, non-canceled package task's pkg tree.
	pkgEntries := make([]verifiedPackageCacheEntry, 0, len(run.plan.Order))
	for _, stepName := range run.plan.Order {
		step := run.plan.Steps[stepName]
		if step == nil || step.Kind != os_build.StepKindPackage || step.ReuseKey == "" {
			continue
		}
		ts := rawSnap.Tasks[stepName]
		if ts == nil || !ts.Complete || ts.Failed || ts.Canceled {
			continue
		}
		ref := ts.OutputRefs["pkg"]
		if ref == nil || ref.GetEmpty() {
			continue
		}
		manifest, err := os_build.InspectUnixFSTree(ctx, childWS, "pkg", ref)
		if err != nil || manifest == nil || strings.TrimSpace(manifest.Digest) == "" {
			continue
		}
		pkgEntries = append(pkgEntries, verifiedPackageCacheEntry{
			ReuseKey:      step.ReuseKey,
			PackageName:   step.PackageName,
			StepName:      stepName,
			RunID:         run.runID,
			ChildSpaceID:  childSpaceID,
			TaskKey:       ts.TaskKey,
			OutputRootRef: ref.MarshalString(),
			OutputDigest:  manifest.Digest,
		})
	}
	if len(pkgEntries) == 0 {
		return
	}

	// Commit verified completed package entries under write lock.
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.verifiedCache)+len(pkgEntries) > maxVerifiedCacheEntries {
		clear(s.verifiedCache)
	}
	for _, entry := range pkgEntries {
		s.verifiedCache[entry.ReuseKey] = entry
	}
}

// evictVerifiedCacheKey removes a stale or corrupt reuse key from memory so
// subsequent plans do not re-attempt it.
func (s *Service) evictVerifiedCacheKey(reuseKey string) {
	s.mu.Lock()
	delete(s.verifiedCache, reuseKey)
	s.mu.Unlock()
}

// collectCandidatePackageCache snapshots verified package entries from memory
// and, when needed (such as after a daemon restart or explicit previous_run_id),
// hydrates verified entries from persisted succeeded graph operations in parentWS.
func (s *Service) collectCandidatePackageCache(
	ctx context.Context,
	previousRunID string,
	workspaceKey string,
) (
	*os_build_showinfo.PackageGraph,
	map[string]verifiedPackageCacheEntry,
) {
	// Snapshot previous graph and in-memory verified caches under read lock.
	s.mu.RLock()
	var prevGraph *os_build_showinfo.PackageGraph
	if prevID := strings.TrimSpace(previousRunID); prevID != "" {
		if prevRun := s.runs[prevID]; prevRun != nil {
			prevGraph = prevRun.graph
		}
	}
	pkgCandidates := make(map[string]verifiedPackageCacheEntry, len(s.verifiedCache))
	maps.Copy(pkgCandidates, s.verifiedCache)
	s.mu.RUnlock()

	// Hydrate verified entries from persisted succeeded operations when memory
	// is cold (post-restart) or previousRunID is not in memory.
	needHydrate := len(pkgCandidates) == 0
	if prevID := strings.TrimSpace(previousRunID); prevID != "" && prevGraph == nil {
		needHydrate = true
	}
	if needHydrate && s.parentWS != nil && s.provisioner != nil {
		s.hydrateVerifiedCacheFromPersistedOps(ctx, previousRunID, workspaceKey, pkgCandidates)
	}
	return prevGraph, pkgCandidates
}

// hydrateVerifiedCacheFromPersistedOps inspects up to maxPersistedCacheHydrateRuns
// persisted succeeded graph operations in parentWS (read-only) to recover
// verified package outputs across daemon restarts.
func (s *Service) hydrateVerifiedCacheFromPersistedOps(
	ctx context.Context,
	previousRunID string,
	workspaceKey string,
	pkgOut map[string]verifiedPackageCacheEntry,
) {
	// List persisted operations for workspaceKey without mutating parentWS.
	ops, err := listBuildOperations(ctx, s.parentWS, workspaceKey)
	if err != nil || len(ops) == 0 {
		return
	}

	// Prioritize previousRunID first, then newest succeeded graph operations.
	prevID := strings.TrimSpace(previousRunID)
	checked := 0
	for _, op := range ops {
		if checked >= maxPersistedCacheHydrateRuns {
			break
		}
		if op.GetMode() != BuildMode_BUILD_MODE_GRAPH {
			continue
		}
		if op.GetPhase() != OperationPhase_OPERATION_PHASE_SUCCEEDED &&
			op.GetPhase() != OperationPhase_OPERATION_PHASE_CANCELED {
			continue
		}
		runID := strings.TrimSpace(op.GetRunId())
		childID := strings.TrimSpace(op.GetChildSpaceId())
		if runID == "" || childID == "" {
			continue
		}
		if prevID != "" && runID != prevID && checked > 0 {
			continue
		}
		checked++
		s.loadVerifiedEntriesFromChildSpace(ctx, runID, childID, pkgOut)
	}
}

// loadVerifiedEntriesFromChildSpace opens one persisted child Space read-only,
// enforces ParentSpaceId + GraphAuditVerified + non-failed/canceled ownership,
// and populates pkgOut from its verified BuildRunRecord and Tasks.
func (s *Service) loadVerifiedEntriesFromChildSpace(
	ctx context.Context,
	runID string,
	childSpaceID string,
	pkgOut map[string]verifiedPackageCacheEntry,
) {
	// Mount the preserved child Space read-only and verify parent ownership and audit state.
	child, release, err := s.provisioner.OpenRunSpace(ctx, childSpaceID)
	if err != nil {
		return
	}
	defer release()
	rec, err := loadBuildRunRecord(ctx, child.WorldState, runID, s.parentSpaceID, childSpaceID)
	if err != nil || !isEligibleCacheSourceRecord(rec) {
		return
	}

	// Map exact Forge step names to (package name, reuse key) from the persisted PreviewPlan.
	nodes := rec.GetPreview().GetNodes()
	pkgOrder := make([]string, 0, len(nodes))
	reuseByPkg := make(map[string]string, len(nodes))
	for _, node := range nodes {
		if node.GetName() != "" {
			pkgOrder = append(pkgOrder, node.GetName())
			if node.GetReuseKey() != "" {
				reuseByPkg[node.GetName()] = node.GetReuseKey()
			}
		}
	}
	stepToPkg := make(map[string]string, len(pkgOrder))
	for pkgName, stepName := range os_build.AssignPackageStepNames(pkgOrder) {
		stepToPkg[stepName] = pkgName
	}

	// Inspect each completed package Task to recover its verified OutputDigest.
	for _, sr := range rec.GetSteps() {
		kind := os_build.StepKind(sr.GetKind())
		if kind == os_build.StepKindPackage {
			pkgName := stepToPkg[sr.GetName()]
			if pkgName == "" {
				pkgName = strings.TrimPrefix(sr.GetName(), "pkg-")
			}
			reuseKey := reuseByPkg[pkgName]
			if reuseKey == "" {
				continue
			}
			if _, exists := pkgOut[reuseKey]; exists {
				continue
			}
			taskBody, terr := forge_task.LookupTaskBody(ctx, child.WorldState, sr.GetTaskKey())
			res := taskBody.GetResult()
			if terr != nil || taskBody.GetTargetRef().GetEmpty() ||
				taskBody.GetTaskState() != forge_task.State_TaskState_COMPLETE ||
				!res.GetSuccess() || res.GetCanceled() || res.GetFailError() != "" {
				continue
			}
			pkgRef := findTaskOutputValueRef(taskBody, "pkg")
			if pkgRef == nil || pkgRef.GetEmpty() {
				continue
			}
			manifest, merr := os_build.InspectUnixFSTree(ctx, child.WorldState, "pkg", pkgRef)
			if merr != nil || manifest == nil || strings.TrimSpace(manifest.Digest) == "" {
				continue
			}
			pkgOut[reuseKey] = verifiedPackageCacheEntry{
				ReuseKey:      reuseKey,
				PackageName:   pkgName,
				StepName:      sr.GetName(),
				RunID:         runID,
				ChildSpaceID:  childSpaceID,
				TaskKey:       sr.GetTaskKey(),
				OutputRootRef: pkgRef.MarshalString(),
				OutputDigest:  manifest.Digest,
			}
		}
	}
}

// isEligibleCacheSourceRecord reports whether rec is an eligible graph build
// owned by this Service's parent Space: either a succeeded, GraphAuditVerified
// run or a canceled run whose individually completed package tasks can be
// verified and reused.
func isEligibleCacheSourceRecord(rec *BuildRunRecord) bool {
	if rec == nil || rec.GetMode() != BuildMode_BUILD_MODE_GRAPH || rec.GetFailed() {
		return false
	}
	if rec.GetCanceled() {
		return true
	}
	return rec.GetGraphAuditVerified()
}

// seedVerifiedPackageCache verifies and copies eligible cached package outputs
// from prior verified child Spaces into dstChild, storing completed Forge cache
// Tasks keyed by exact forge_task.NewReuseKey. Assembly always executes freshly
// against the current workspace config and image requirements. Any missing,
// unverified, cross-Space, or digest-mismatched artifact is rejected fail-closed
// and omitted from the returned cache map so the package and its reverse-dependency
// closure rebuild cleanly.
func (s *Service) seedVerifiedPackageCache(
	ctx context.Context,
	dstChild *os_build.ChildSpace,
	graph *os_build_showinfo.PackageGraph,
	prelimPlan *os_build.Plan,
	pkgCandidates map[string]verifiedPackageCacheEntry,
	ts time.Time,
) map[string]os_build_showinfo.CachedArtifact {
	// Fast path when no candidate cache entries exist or no provisioner is available.
	if s.provisioner == nil || dstChild == nil || graph == nil || prelimPlan == nil || len(pkgCandidates) == 0 {
		return nil
	}

	// Filter candidates topologically so a package is eligible only when all
	// direct dependencies are also eligible.
	eligible := make(map[string]verifiedPackageCacheEntry, len(graph.Order))
	for _, pkgName := range graph.Order {
		node := graph.Nodes[pkgName]
		if node == nil || node.ReuseKey == "" {
			continue
		}
		entry, ok := pkgCandidates[node.ReuseKey]
		if !ok || strings.TrimSpace(entry.ChildSpaceID) == "" || strings.TrimSpace(entry.OutputDigest) == "" {
			continue
		}
		allDepsEligible := true
		for _, dep := range node.Dependencies {
			if _, depOK := eligible[dep]; !depOK {
				allDepsEligible = false
				break
			}
		}
		if allDepsEligible {
			eligible[pkgName] = entry
		}
	}
	if len(eligible) == 0 {
		return nil
	}

	// Open each distinct source child Space once and verify BuildRunRecord ownership.
	sources := make(map[string]*openedCacheSource)
	defer func() {
		for _, src := range sources {
			if src != nil && src.release != nil {
				src.release()
			}
		}
	}()

	// Look up or mount and verify one source child Space per (childSpaceID, runID).
	openSource := func(childSpaceID, runID string) *openedCacheSource {
		// Return cached source mount if already opened in this seeding pass.
		key := childSpaceID + "|" + runID
		if src, ok := sources[key]; ok {
			return src
		}

		// Mount the source child Space and enforce ParentSpaceId + GraphAuditVerified ownership.
		child, release, err := s.provisioner.OpenRunSpace(ctx, childSpaceID)
		if err != nil {
			src := &openedCacheSource{valid: false}
			sources[key] = src
			return src
		}
		rec, err := loadBuildRunRecord(ctx, child.WorldState, runID, s.parentSpaceID, childSpaceID)
		if err != nil || !isEligibleCacheSourceRecord(rec) {
			release()
			src := &openedCacheSource{valid: false}
			sources[key] = src
			return src
		}
		src := &openedCacheSource{child: child, release: release, rec: rec, valid: true}
		sources[key] = src
		return src
	}

	// Index step names by package name from prelimPlan.Order.
	stepByPkg := make(map[string]*os_build.StepPlan, len(graph.Order))
	for _, stepName := range prelimPlan.Order {
		step := prelimPlan.Steps[stepName]
		if step != nil && step.Kind == os_build.StepKindPackage {
			stepByPkg[step.PackageName] = step
		}
	}

	// Verify, copy, and seed each eligible package in topological order.
	seededCache := make(map[string]os_build_showinfo.CachedArtifact, len(eligible))
	seededPkgRefs := make(map[string]*block.BlockRef, len(eligible))
	for _, pkgName := range graph.Order {
		// Skip packages whose candidate entry or target metadata is absent.
		entry, ok := eligible[pkgName]
		if !ok {
			continue
		}
		node := graph.Nodes[pkgName]
		step := stepByPkg[pkgName]
		if node == nil || step == nil || step.Target == nil {
			continue
		}

		// Cascade invalidation if any direct dependency failed verification or seeding.
		allDepsSeeded := true
		for _, dep := range node.Dependencies {
			if _, depOK := seededPkgRefs[dep]; !depOK {
				allDepsSeeded = false
				break
			}
		}
		if !allDepsSeeded {
			continue
		}

		// Require a verified, ParentSpaceId-matched source child Space.
		src := openSource(entry.ChildSpaceID, entry.RunID)
		if !src.valid {
			s.evictVerifiedCacheKey(entry.ReuseKey)
			continue
		}

		// Verify the source Forge Task and read-back digest of its pkg output tree.
		copiedPkgRef, seedTaskKey, err := s.verifyAndSeedPackageTask(
			ctx,
			src.child.WorldState,
			dstChild.WorldState,
			dstChild.Engine,
			entry,
			step,
			stepByPkg,
			seededPkgRefs,
			ts,
		)
		if err != nil {
			s.le.WithError(err).WithField("pkg", pkgName).Warn("rejected stale or unreadable cached package artifact")
			s.evictVerifiedCacheKey(entry.ReuseKey)
			continue
		}
		seededPkgRefs[pkgName] = copiedPkgRef
		seededCache[node.ReuseKey] = os_build_showinfo.CachedArtifact{
			ReuseKey:      node.ReuseKey,
			TaskKey:       seedTaskKey,
			OutputRootRef: copiedPkgRef.MarshalString(),
			OutputDigest:  entry.OutputDigest,
		}
	}

	// Return nil when no package passed verification and seeding.
	if len(seededCache) == 0 {
		return nil
	}
	return seededCache
}

// verifyAndSeedPackageTask validates entry's source Task and pkg output digest
// in srcWS, copies the verified pkg tree (and optional pkg.log) into dstEngine,
// computes the exact Forge reuse key for step.Target, and writes a completed
// seed Forge Task in dstEngine.
func (s *Service) verifyAndSeedPackageTask(
	ctx context.Context,
	srcWS world.WorldState,
	dstWS world.WorldState,
	dstEngine world.Engine,
	entry verifiedPackageCacheEntry,
	step *os_build.StepPlan,
	stepByPkg map[string]*os_build.StepPlan,
	seededPkgRefs map[string]*block.BlockRef,
	ts time.Time,
) (*block.BlockRef, string, error) {
	// Require a completed, successful, non-canceled source Forge Task with its Target.
	srcTask, srcTarget, err := lookupTaskWithTarget(ctx, srcWS, entry.TaskKey)
	if err != nil {
		return nil, "", errors.Wrap(err, "lookup cached source task")
	}
	if srcTask.GetTaskState() != forge_task.State_TaskState_COMPLETE ||
		!srcTask.GetResult().GetSuccess() ||
		srcTask.GetResult().GetCanceled() ||
		srcTask.GetResult().GetFailError() != "" {
		return nil, "", errors.New("cached source task is not complete and successful")
	}

	// Independently verify source task provenance against the destination target and inputs.
	resolvedInputs, err := resolveTargetInputsForSeed(step.Target, stepByPkg, seededPkgRefs)
	if err != nil {
		return nil, "", err
	}
	forgeReuseKey, err := forge_task.NewReuseKey(step.Target, resolvedInputs)
	if err != nil || forgeReuseKey == "" {
		return nil, "", errors.Errorf("compute forge reuse key for %q: %v", step.Name, err)
	}
	if err := verifySourceTaskProvenance(ctx, srcWS, dstWS, srcTask, srcTarget, step.Target, resolvedInputs); err != nil {
		return nil, "", errors.Wrapf(err, "cached source task provenance mismatch for %q", step.Name)
	}

	// Verify the source pkg output tree digest matches entry.OutputDigest.
	srcPkgRef := findTaskOutputValueRef(srcTask, "pkg")
	if srcPkgRef == nil || srcPkgRef.GetEmpty() {
		return nil, "", errors.New("cached source task missing pkg output")
	}
	manifest, err := os_build.InspectUnixFSTree(ctx, srcWS, "pkg", srcPkgRef)
	if err != nil {
		return nil, "", errors.Wrap(err, "inspect cached pkg output tree")
	}
	if manifest == nil || manifest.Digest != entry.OutputDigest {
		var gotDigest string
		if manifest != nil {
			gotDigest = manifest.Digest
		}
		return nil, "", errors.Errorf("cached pkg output digest mismatch: got %q, want %q", gotDigest, entry.OutputDigest)
	}

	// Copy verified pkg tree and optional pkg.log into the destination child Space.
	dstPkgKey := "os-build/cache/pkg/" + step.Name
	copiedPkgRef, err := os_build.CopyUnixFSTreeBetweenWorlds(ctx, srcWS, srcPkgRef, dstEngine, dstPkgKey, ts)
	if err != nil {
		return nil, "", errors.Wrap(err, "copy cached pkg tree into child space")
	}
	outputs := []*forge_value.Value{
		forge_value.NewValueWithBlockRef("pkg", copiedPkgRef),
	}
	if srcLogRef := findTaskOutputValueRef(srcTask, "pkg.log"); srcLogRef != nil && !srcLogRef.GetEmpty() {
		if copiedLogRef, lerr := os_build.CopyBlockOutputBetweenWorlds(ctx, srcWS, srcLogRef, dstEngine); lerr == nil && copiedLogRef != nil {
			outputs = append(outputs, forge_value.NewValueWithBlockRef("pkg.log", copiedLogRef))
		}
	}

	// Store the completed seed Forge Task and its reuse-key graph quad in dstEngine.
	seedTaskKey := "forge/task/os-cache-" + step.Name
	if err := storeCompletedSeedTask(ctx, dstEngine, seedTaskKey, step.Name, outputs, forgeReuseKey); err != nil {
		return nil, "", err
	}
	return copiedPkgRef, seedTaskKey, nil
}

// resolveTargetInputsForSeed resolves a Target's declared VALUE and TASK_OUTPUT
// inputs using seededPkgRefs so forge_task.NewReuseKey matches the exact runtime
// ValueSet.Inputs Forge will build when the Task transitions to PENDING.
func resolveTargetInputsForSeed(
	tgt *forge_target.Target,
	stepByPkg map[string]*os_build.StepPlan,
	seededPkgRefs map[string]*block.BlockRef,
) (forge_value.ValueSlice, error) {
	// Map upstream TaskKey -> package name for fast TASK_OUTPUT lookup.
	pkgByTaskKey := make(map[string]string, len(stepByPkg))
	for pkgName, st := range stepByPkg {
		if st != nil {
			pkgByTaskKey[st.TaskKey] = pkgName
		}
	}

	// Resolve each declared input into a concrete forge_value.Value.
	resolved := make(forge_value.ValueSlice, 0, len(tgt.GetInputs()))
	for _, in := range tgt.GetInputs() {
		switch in.GetInputType() {
		case forge_target.InputType_InputType_VALUE:
			if in.GetValue().SizeVT() == 0 {
				return nil, errors.Errorf("target input %q has empty value", in.GetName())
			}
			val := in.GetValue().CloneVT()
			val.Name = in.GetName()
			resolved = append(resolved, val)
		case forge_target.InputType_InputType_TASK_OUTPUT:
			taskKey := in.GetTaskOutput().GetTaskKey()
			depPkg, ok := pkgByTaskKey[taskKey]
			if !ok {
				return nil, errors.Errorf("target input %q references unknown task %q", in.GetName(), taskKey)
			}
			predRef, ok := seededPkgRefs[depPkg]
			if !ok || predRef == nil || predRef.GetEmpty() {
				return nil, errors.Errorf("predecessor %q not seeded for input %q", depPkg, in.GetName())
			}
			resolved = append(resolved, forge_value.NewValueWithBlockRef(in.GetName(), predRef))
		default:
			return nil, errors.Errorf("unsupported target input type %s for %q", in.GetInputType().String(), in.GetName())
		}
	}
	return resolved, nil
}

// storeCompletedSeedTask writes a completed Forge Task and its reuse-key graph
// quad into dstEngine in one short transaction so Forge's TxCompleteCached can
// adopt its verified outputs with zero compile passes.
func storeCompletedSeedTask(
	ctx context.Context,
	dstEngine world.Engine,
	taskKey string,
	name string,
	outputs []*forge_value.Value,
	forgeReuseKey string,
) error {
	// Sort outputs deterministically and commit the seed Task + reuse quad.
	vs := forge_target.NewValueSet()
	vs.Outputs = slices.Clone(outputs)
	vs.SortValues()
	task := &forge_task.Task{
		TaskState: forge_task.State_TaskState_COMPLETE,
		Name:      name,
		ValueSet:  vs,
		Result:    forge_value.NewResultWithSuccess(),
	}
	return world.ExecTransaction(ctx, dstEngine, true, func(ctx context.Context, ws world.WorldState) error {
		// Create the completed seed Task object in dstEngine.
		obj, _, err := world.CreateWorldObject(ctx, ws, taskKey, func(bcs *block.Cursor) error {
			bcs.SetBlock(task, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}

		// Record the Forge Task type and reuse-key graph quad atomically.
		if err := world_types.SetObjectType(ctx, ws, taskKey, forge_task.TaskTypeID); err != nil {
			return err
		}
		return ws.SetGraphQuad(ctx, forge_task.NewTaskToReuseKeyQuad(taskKey, forgeReuseKey))
	})
}

// findTaskOutputValueRef locates the named output BlockRef on a Forge Task.
func findTaskOutputValueRef(task *forge_task.Task, name string) *block.BlockRef {
	for _, out := range task.GetValueSet().GetOutputs() {
		if out.GetName() == name {
			return out.GetBlockRef()
		}
	}
	return nil
}

// lookupTaskWithTarget loads a Forge Task and its referenced Target from ws.
func lookupTaskWithTarget(
	ctx context.Context,
	ws world.WorldState,
	taskKey string,
) (*forge_task.Task, *forge_target.Target, error) {
	// Fetch the Task world object and release it before returning.
	tObj, exists, err := ws.GetObject(ctx, taskKey)
	defer world.ReleaseObjectState(tObj)
	if err != nil {
		return nil, nil, err
	}
	if !exists || tObj == nil {
		return nil, nil, errors.Errorf("task %q not found", taskKey)
	}

	// Unmarshal the Task body and follow its TargetRef to verify execution provenance.
	var srcTask *forge_task.Task
	var srcTarget *forge_target.Target
	if _, _, err := world.AccessObjectState(ctx, tObj, false, func(bcs *block.Cursor) error {
		// Decode the Task body and follow its TargetRef block.
		task, uerr := block.UnmarshalBlock[forge_task.Task](ctx, bcs)
		if uerr != nil {
			return uerr
		}
		if task.GetTargetRef().GetEmpty() {
			return errors.Errorf("task %q missing target ref", taskKey)
		}
		tgt, _, terr := task.FollowTargetRef(ctx, bcs)
		if terr != nil {
			return terr
		}
		srcTask = task
		srcTarget = tgt
		return nil
	}); err != nil {
		return nil, nil, err
	}
	return srcTask, srcTarget, nil
}

// verifySourceTaskProvenance checks that srcTask actually executed the same
// Target Exec/Outputs and resolved non-ignored input contents as dstTarget,
// comparing UnixFS input trees by content digest when child-Space mtimes differ.
func verifySourceTaskProvenance(
	ctx context.Context,
	srcWS world.WorldState,
	dstWS world.WorldState,
	srcTask *forge_task.Task,
	srcTarget *forge_target.Target,
	dstTarget *forge_target.Target,
	dstInputs forge_value.ValueSlice,
) error {
	// Confirm both targets declare reusable outputs and identical Exec + Outputs.
	if !srcTarget.GetExec().GetReuseOutputs() || !dstTarget.GetExec().GetReuseOutputs() {
		return errors.New("source or destination target does not declare reusable outputs")
	}
	srcSpec, err := (&forge_target.Target{Exec: srcTarget.GetExec(), Outputs: srcTarget.GetOutputs()}).MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal source target spec")
	}
	dstSpec, err := (&forge_target.Target{Exec: dstTarget.GetExec(), Outputs: dstTarget.GetOutputs()}).MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal destination target spec")
	}
	if !bytes.Equal(srcSpec, dstSpec) {
		return errors.New("source target exec/outputs differ from destination target")
	}

	// Index non-ignored source and destination inputs by name and require exact set equality.
	ignore := make(map[string]struct{}, len(dstTarget.GetExec().GetReuseIgnoreInputs()))
	for _, name := range dstTarget.GetExec().GetReuseIgnoreInputs() {
		ignore[name] = struct{}{}
	}
	srcByName, err := indexNonIgnoredInputs(srcTask.GetValueSet().GetInputs(), ignore, "source")
	if err != nil {
		return err
	}
	dstByName := make(map[string]*forge_value.Value, len(dstInputs))
	for _, in := range dstInputs {
		if _, skip := ignore[in.GetName()]; !skip {
			if _, dup := dstByName[in.GetName()]; dup {
				return errors.Errorf("duplicate destination input %q", in.GetName())
			}
			dstByName[in.GetName()] = in
		}
	}
	if len(srcByName) != len(dstByName) {
		return errors.Errorf("input count mismatch: source=%d destination=%d", len(srcByName), len(dstByName))
	}

	// Require each non-ignored input value to match verbatim or by UnixFS tree digest.
	for name, dstVal := range dstByName {
		srcVal, ok := srcByName[name]
		if !ok {
			return errors.Errorf("source task missing input %q", name)
		}
		srcBytes, serr := srcVal.MarshalVT()
		dstBytes, derr := dstVal.MarshalVT()
		if serr == nil && derr == nil && bytes.Equal(srcBytes, dstBytes) {
			continue
		}
		srcRef := srcVal.GetBlockRef()
		dstRef := dstVal.GetBlockRef()
		if srcRef == nil || srcRef.GetEmpty() || dstRef == nil || dstRef.GetEmpty() || dstWS == nil {
			return errors.Errorf("input %q value mismatch", name)
		}
		srcMan, smErr := os_build.InspectUnixFSTree(ctx, srcWS, name, srcRef)
		dstMan, dmErr := os_build.InspectUnixFSTree(ctx, dstWS, name, dstRef)
		if smErr != nil || dmErr != nil || srcMan == nil || dstMan == nil || srcMan.Digest == "" || srcMan.Digest != dstMan.Digest {
			return errors.Errorf("input %q tree digest mismatch", name)
		}
	}
	return nil
}

// indexNonIgnoredInputs indexes inputs not in ignore by name, rejecting duplicates.
func indexNonIgnoredInputs(
	inputs []*forge_value.Value,
	ignore map[string]struct{},
	side string,
) (map[string]*forge_value.Value, error) {
	byName := make(map[string]*forge_value.Value, len(inputs))
	for _, in := range inputs {
		if _, skip := ignore[in.GetName()]; skip {
			continue
		}
		if _, dup := byName[in.GetName()]; dup {
			return nil, errors.Errorf("duplicate %s input %q", side, in.GetName())
		}
		byName[in.GetName()] = in
	}
	return byName, nil
}
