package os_workspace_authoring

import (
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// workspaceSession holds mutable per-workspace authoring state guarded by the
// controller's broadcast lock.
type workspaceSession struct {
	// sessionID uniquely identifies this ImportProject incarnation so an
	// in-flight solve or save from a prior session can never clobber a re-import.
	sessionID uint64
	// workspaceKey identifies the os/workspace World object.
	workspaceKey string
	// sourceRoot holds the read-only SkiffOS or Buildroot root path.
	sourceRoot string
	// extraConfigRoots holds optional read-only extra config roots.
	extraConfigRoots []string
	// linuxSourceDir optionally points to a pre-extracted read-only Linux tree.
	linuxSourceDir string
	// linuxTarballDir optionally points to a read-only Buildroot dl/linux directory.
	linuxTarballDir string
	// buildrootHostDir optionally points to a trusted worker-local read-only Buildroot host/ sysroot.
	buildrootHostDir string
	// project holds the loaded read-only SkiffOS project metadata.
	project *os_kconfig.SkiffOSProject
	// baseWorkspace holds the committed workspace snapshot at committedRevision.
	baseWorkspace *os_workspace.SkiffOSWorkspace
	// draftWorkspace holds the active edited workspace draft.
	draftWorkspace *os_workspace.SkiffOSWorkspace
	// committedRevision records the last committed World draft_revision.
	committedRevision uint64
	// activeDraftRevision records the monotonic revision of the current draft.
	activeDraftRevision uint64
	// activeAttemptID identifies the unique active ResolveDraft attempt for activeDraftRevision.
	activeAttemptID uint64
	// activeBaseRevision records the BaseCommittedRevision submitted with activeAttemptID.
	activeBaseRevision uint64
	// resolvedBaseRevision records the exact BaseCommittedRevision validated by the
	// active SolveResolved state so SaveDraft can never write against a newer head.
	resolvedBaseRevision uint64
	// activeDraftDigest records the canonical digest of the payload bound to activeAttemptID.
	activeDraftDigest string
	// layerPlan holds the latest resolved SkiffOS layer plan.
	layerPlan *os_workspace.LayerPlan
	// solveState holds the active Kconfig solve lifecycle state.
	solveState *os_workspace.SolveState
	// pendingEdits holds the explicit Kconfig edits across Buildroot and Linux tabs.
	pendingEdits []*os_kconfig.KconfigEdit
	// catalogs caches initial DomainCatalog snapshots by domain.
	catalogs map[os_kconfig.KconfigDomain]*os_kconfig.DomainCatalog
	// catalogKeys records the layer plan and saved workspace digests for each cached catalog.
	catalogKeys map[os_kconfig.KconfigDomain]string
	// upstreamClean records whether read-only source verification passed.
	upstreamClean bool
	// version increments on every state mutation to wake WatchAuthoringState streams.
	version uint64
}

// snapshot returns a cloned WorkspaceAuthoringState for wire emission.
func (s *workspaceSession) snapshot() *os_workspace.WorkspaceAuthoringState {
	// Clone pending edits so callers cannot mutate session slices.
	edits := make([]*os_kconfig.KconfigEdit, len(s.pendingEdits))
	for i, edit := range s.pendingEdits {
		edits[i] = edit.CloneVT()
	}
	return &os_workspace.WorkspaceAuthoringState{
		WorkspaceKey:        s.workspaceKey,
		Workspace:           s.draftWorkspace.CloneVT(),
		CommittedRevision:   s.committedRevision,
		ActiveDraftRevision: s.activeDraftRevision,
		LayerPlan:           s.layerPlan.CloneVT(),
		SolveState:          s.solveState.CloneVT(),
		PendingEdits:        edits,
		UpstreamClean:       s.upstreamClean,
	}
}
