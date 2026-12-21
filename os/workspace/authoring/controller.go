// Package os_workspace_authoring implements the integrated Spacewave OS
// Workspace authoring controller, StarPC service, stale-response fencing,
// concurrent conflict detection, and verified minimal-fragment persistence.
//
// SECURITY BOUNDARY: AuthoringController accepts host source_root paths for
// local trusted fixture evaluation. It MUST NOT be exposed on untrusted
// network or production Space resource buses until ImportProject resolves
// pinned Space object keys inside forge/lib/sandbox with Worker-local paths.
package os_workspace_authoring

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// authoringSessionKey scopes an in-memory authoring draft to one authenticated
// caller peer and workspace object key. Empty callerPeerID preserves local
// in-process session behavior.
type authoringSessionKey struct {
	// callerPeerID is the authenticated remote caller peer, or empty locally.
	callerPeerID string
	// wsKey is the trimmed Space World workspace object key.
	wsKey string
}

// sessionKeyFromContext builds the caller-isolated session map key for wsKey.
func sessionKeyFromContext(ctx context.Context, wsKey string) authoringSessionKey {
	return authoringSessionKey{
		callerPeerID: strings.TrimSpace(objecttype.CallerFromContext(ctx).PeerID),
		wsKey:        strings.TrimSpace(wsKey),
	}
}

// AuthoringController coordinates pinned SkiffOS project import, layer
// dependency resolution, native Buildroot and Linux Kconfig solving,
// revision fencing, conflict detection, and verified World persistence.
type AuthoringController struct {
	// le logs authoring lifecycle transitions.
	le *logrus.Entry
	// engine evaluates pinned Buildroot and Linux Kconfig trees.
	engine os_kconfig.Engine
	// worldState persists committed workspaces when non-nil.
	worldState world.WorldState
	// sender identifies the local writer peer for World ops.
	sender peer.ID
	// scratchRoot holds the trusted parent directory for private per-op temp dirs.
	scratchRoot string
	// linuxSourceDir optionally points to a read-only Linux kernel tree.
	linuxSourceDir string
	// linuxTarballDir optionally points to a read-only Linux tarball cache.
	linuxTarballDir string
	// buildrootHostDir optionally points to a trusted worker-local read-only Buildroot host/ sysroot.
	buildrootHostDir string
	// now supplies deterministic timestamps in tests and wall-clock time in production.
	now func() time.Time

	// bcast guards sessions, nextSessionID, and nextAttemptID, and notifies watchers.
	bcast broadcast.Broadcast
	// sessions maps caller-scoped workspace keys to active authoring sessions.
	sessions map[authoringSessionKey]*workspaceSession
	// nextSessionID assigns a unique monotonic session ID on each ImportProject.
	nextSessionID uint64
	// nextAttemptID assigns a unique monotonic solve attempt ID on each ResolveDraft.
	nextAttemptID uint64
}

// NewAuthoringController constructs an AuthoringController backed by engine
// and optional World storage and scratch paths.
func NewAuthoringController(
	le *logrus.Entry,
	engine os_kconfig.Engine,
	opts ControllerOptions,
) *AuthoringController {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &AuthoringController{
		le:               le,
		engine:           engine,
		worldState:       opts.WorldState,
		sender:           opts.Sender,
		scratchRoot:      opts.ScratchRoot,
		linuxSourceDir:   opts.LinuxSourceDir,
		linuxTarballDir:  opts.LinuxTarballDir,
		buildrootHostDir: opts.BuildrootHostDir,
		now:              nowFn,
		sessions:         make(map[authoringSessionKey]*workspaceSession),
	}
}

// ImportProject imports an existing pinned SkiffOS or Buildroot project
// strictly read-only without rewriting any upstream files.
func (c *AuthoringController) ImportProject(
	ctx context.Context,
	req *os_workspace.ImportProjectRequest,
) (*os_workspace.ImportProjectResponse, error) {
	// Validate the request and load the pinned project tree read-only.
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return nil, errors.New("authoring: workspace_key is required")
	}
	if strings.TrimSpace(req.GetSourceRoot()) == "" {
		return nil, errors.New("authoring: source_root is required")
	}
	project, err := os_kconfig.LoadSkiffOSProject(req.GetSourceRoot(), req.GetExtraConfigRoots())
	if err != nil {
		return nil, errors.Wrap(err, "import skiffos project")
	}

	// Build initial workspace metadata from either a saved World object or request inputs.
	wsKey := strings.TrimSpace(req.GetWorkspaceKey())
	wsName := strings.TrimSpace(req.GetSkiffWorkspaceName())
	if wsName == "" {
		wsName = "default"
	}
	var committedRev uint64
	var baseWS *os_workspace.SkiffOSWorkspace
	if c.worldState != nil {
		stored, exists, rerr := os_workspace.ReadWorkspace(ctx, c.worldState, wsKey)
		if rerr != nil {
			return nil, errors.Wrap(rerr, "read existing workspace")
		}
		if exists && stored != nil {
			baseWS = stored.CloneVT()
			committedRev = stored.GetDraftRevision()
		}
	}

	// Derive the initial draft workspace and resolve its layer plan.
	skiffRev := readGitRevision(req.GetSourceRoot())
	brRev := readGitRevision(filepath.Join(req.GetSourceRoot(), "buildroot"))
	draftWS := baseWS.CloneVT()
	if draftWS == nil {
		layers := make([]*os_workspace.SkiffOSLayer, 0, len(req.GetSkiffConfig()))
		for _, name := range req.GetSkiffConfig() {
			trimmed := strings.TrimSpace(name)
			if trimmed == "" {
				continue
			}
			layers = append(layers, &os_workspace.SkiffOSLayer{
				Name:           trimmed,
				SourceRevision: skiffRev,
			})
		}
		board := ""
		if len(layers) > 0 {
			board = layers[0].GetName()
		}
		mode := req.GetSourceMode()
		if mode == os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_UNKNOWN {
			mode = os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SKIFFOS
		}
		draftWS = &os_workspace.SkiffOSWorkspace{
			Name:               filepath.Base(wsKey),
			Board:              board,
			Layers:             layers,
			SkiffWorkspaceName: wsName,
			SkiffosRevision:    skiffRev,
			BuildrootRevision:  brRev,
			SourceMode:         mode,
		}
	}
	plan, err := resolveProjectLayers(project, draftWS)
	if err != nil {
		return nil, err
	}
	protoPlan := convertLayerPlan(plan)

	// Store the new session with a unique sessionID and broadcast its initial snapshot.
	var snap *os_workspace.WorkspaceAuthoringState
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Allocate a fresh session incarnation so stale in-flight ops cannot clobber it.
		c.nextSessionID++
		sess := &workspaceSession{
			sessionID:           c.nextSessionID,
			workspaceKey:        wsKey,
			sourceRoot:          req.GetSourceRoot(),
			extraConfigRoots:    slices.Clone(req.GetExtraConfigRoots()),
			linuxSourceDir:      c.linuxSourceDir,
			linuxTarballDir:     c.linuxTarballDir,
			buildrootHostDir:    c.buildrootHostDir,
			project:             project,
			baseWorkspace:       baseWS.CloneVT(),
			draftWorkspace:      draftWS.CloneVT(),
			committedRevision:   committedRev,
			activeDraftRevision: committedRev,
			layerPlan:           protoPlan,
			solveState: &os_workspace.SolveState{
				DraftRevision: committedRev,
				State:         &os_workspace.SolveState_Idle{Idle: &os_workspace.SolveIdle{}},
			},
			catalogs:      make(map[os_kconfig.KconfigDomain]*os_kconfig.DomainCatalog),
			catalogKeys:   make(map[os_kconfig.KconfigDomain]string),
			upstreamClean: true,
			version:       1,
		}
		c.sessions[sessionKeyFromContext(ctx, wsKey)] = sess
		snap = sess.snapshot()
		broadcast()
	})
	return &os_workspace.ImportProjectResponse{
		State:           snap,
		AvailableLayers: collectAvailableLayers(project),
	}, nil
}

// PreviewLayers computes SkiffOS dependency expansion, shared dependency links,
// cycle checks, and merge order without mutating the committed workspace.
func (c *AuthoringController) PreviewLayers(
	ctx context.Context,
	req *os_workspace.PreviewLayersRequest,
) (*os_workspace.PreviewLayersResponse, error) {
	// Look up the loaded project for the requested workspace session.
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return nil, errors.New("authoring: workspace_key is required")
	}
	sess, err := c.requireSession(ctx, req.GetWorkspaceKey())
	if err != nil {
		return nil, err
	}

	// Build a temporary workspace slice with the proposed board and layers and resolve it.
	proposed := &os_workspace.SkiffOSWorkspace{
		Board:              req.GetBoard(),
		Layers:             req.GetLayers(),
		SkiffWorkspaceName: sess.draftWorkspace.GetSkiffWorkspaceName(),
	}
	plan, err := resolveProjectLayers(sess.project, proposed)
	if err != nil {
		return nil, err
	}
	return &os_workspace.PreviewLayersResponse{
		LayerPlan: convertLayerPlan(plan),
	}, nil
}

// GetCatalog returns the initial Kconfig menu hierarchy and symbol catalog once
// per pinned source revision, caching the result in the session.
func (c *AuthoringController) GetCatalog(
	ctx context.Context,
	req *os_workspace.GetCatalogRequest,
) (*os_workspace.GetCatalogResponse, error) {
	// Validate the request workspace key and domain.
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return nil, errors.New("authoring: workspace_key is required")
	}
	domain := req.GetDomain()
	if domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_UNKNOWN {
		return nil, os_kconfig.ErrInvalidDomain
	}

	// Read cached catalog and session identity under the broadcast lock.
	var (
		sessionID        uint64
		cached           *os_kconfig.DomainCatalog
		cachedBrCat      *os_kconfig.DomainCatalog
		cachedBrDigest   string
		cachedDomDigest  string
		project          *os_kconfig.SkiffOSProject
		draftWS          *os_workspace.SkiffOSWorkspace
		sourceRoot       string
		linuxSrc         string
		linuxTar         string
		buildrootHostDir string
	)
	sessKey := sessionKeyFromContext(ctx, req.GetWorkspaceKey())
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if sess, ok := c.sessions[sessKey]; ok {
			sessionID = sess.sessionID
			cached = sess.catalogs[domain]
			cachedDomDigest = sess.catalogKeys[domain]
			cachedBrCat = sess.catalogs[os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT]
			cachedBrDigest = sess.catalogKeys[os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT]
			project = sess.project
			draftWS = sess.draftWorkspace.CloneVT()
			sourceRoot = sess.sourceRoot
			linuxSrc = sess.linuxSourceDir
			linuxTar = sess.linuxTarballDir
			buildrootHostDir = sess.buildrootHostDir
		}
	})

	// Return cached catalog immediately when its plan digest still matches.
	if project == nil {
		return nil, os_workspace.ErrWorkspaceNotFound
	}
	plan, err := resolveProjectLayers(project, draftWS)
	if err != nil {
		return nil, err
	}
	catalogKey := plan.PlanDigest + ":" + draftWS.CanonicalDigest()
	if cached != nil && cachedDomDigest == catalogKey {
		return &os_workspace.GetCatalogResponse{Catalog: cached.CloneVT()}, nil
	}
	if c.engine == nil {
		return nil, os_kconfig.ErrNativeToolUnavailable
	}

	// Allocate an isolated private temp scratch dir for this catalog operation.
	opScratch, cleanupScratch, err := c.allocOpScratchDir("kconfig-catalog")
	if err != nil {
		return nil, err
	}
	defer cleanupScratch()

	// Derive the exact Linux kernel version from resolved Buildroot settings when loading Linux.
	var newlyResolvedBrCat *os_kconfig.DomainCatalog
	if domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX {
		var matchingBrCat *os_kconfig.DomainCatalog
		if cachedBrCat != nil && cachedBrDigest == catalogKey {
			matchingBrCat = cachedBrCat
		}
		linuxVer, brCat, lerr := c.deriveBuildrootLinuxVersion(
			ctx, sourceRoot, opScratch, linuxSrc, linuxTar, draftWS, nil, plan, matchingBrCat, nil,
		)
		if lerr != nil {
			return nil, lerr
		}
		if brCat != nil {
			newlyResolvedBrCat = brCat
		}
		if linuxVer != "" {
			draftWS.LinuxRevision = linuxVer
		}
	}

	// Invoke the Kconfig engine outside the broadcast lock.
	evalReq := buildEvaluateRequest(domain, sourceRoot, opScratch, linuxSrc, linuxTar, buildrootHostDir, draftWS, plan, 0, nil)
	catalog, err := c.engine.Catalog(ctx, evalReq)
	if err != nil {
		return nil, err
	}
	derivedLinuxVer := ""
	if domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT {
		derivedLinuxVer = deriveLinuxVersionFromSymbols(catalog.GetSymbols())
	} else if newlyResolvedBrCat != nil {
		derivedLinuxVer = deriveLinuxVersionFromSymbols(newlyResolvedBrCat.GetSymbols())
	}

	// Cache the catalog (and any derived Linux version) only if the same session is still active.
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if sess, ok := c.sessions[sessKey]; ok && sess.sessionID == sessionID {
			sess.catalogs[domain] = catalog.CloneVT()
			sess.catalogKeys[domain] = catalogKey
			if newlyResolvedBrCat != nil {
				sess.catalogs[os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT] = newlyResolvedBrCat.CloneVT()
				sess.catalogKeys[os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT] = catalogKey
			}
			if derivedLinuxVer != "" && sess.draftWorkspace != nil && sess.draftWorkspace.GetLinuxRevision() == "" {
				sess.draftWorkspace.LinuxRevision = derivedLinuxVer
			}
		}
	})
	return &os_workspace.GetCatalogResponse{Catalog: catalog.CloneVT()}, nil
}

// ResolveDraft executes native Buildroot and/or Linux Kconfig resolution for a
// specific draft revision, enforcing session identity, unique solve attempts,
// same-revision payload guards, base revision checks, and guaranteed terminal
// settlement out of SolveRunning.
func (c *AuthoringController) ResolveDraft(
	ctx context.Context,
	req *os_workspace.ResolveDraftRequest,
) (*os_workspace.ResolveDraftResponse, error) {
	// Validate inputs and enforce session/revision/attempt ordering under the lock.
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return nil, errors.New("authoring: workspace_key is required")
	}
	wsKey := strings.TrimSpace(req.GetWorkspaceKey())
	draftRev := req.GetDraftRevision()
	payloadDigest := computeDraftPayloadDigest(req.GetWorkspace(), req.GetEdits())
	var (
		sessionID        uint64
		attemptID        uint64
		project          *os_kconfig.SkiffOSProject
		sourceRoot       string
		linuxSrc         string
		linuxTar         string
		buildrootHostDir string
		committedRev     uint64
		activeRev        uint64
		priorPlan        *os_workspace.LayerPlan
		priorResolved    *os_workspace.SolveResolved
		priorResolvedAt  uint64
		baseWS           *os_workspace.SkiffOSWorkspace
		draftWS          *os_workspace.SkiffOSWorkspace
		found            bool
		staleReason      string
		baseMismatch     bool
	)
	sessKey := sessionKeyFromContext(ctx, wsKey)
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Look up the workspace session and copy its base metadata.
		sess, ok := c.sessions[sessKey]
		if !ok {
			return
		}
		found = true
		sessionID = sess.sessionID
		committedRev = sess.committedRevision
		activeRev = sess.activeDraftRevision
		priorPlan = sess.layerPlan.CloneVT()
		baseWS = sess.baseWorkspace.CloneVT()

		// Capture any previously resolved snapshot for stale fallback.
		if sess.solveState != nil {
			if r := sess.solveState.GetResolved(); r != nil {
				priorResolved = r.CloneVT()
				priorResolvedAt = sess.solveState.GetDraftRevision()
			} else if st := sess.solveState.GetStale(); st != nil && st.GetLastResolved().SizeVT() != 0 {
				priorResolved = st.GetLastResolved().CloneVT()
				priorResolvedAt = st.GetLastResolvedRevision()
			}
		}

		// Reject requests targeting a stale or future baseCommittedRevision.
		if req.GetBaseCommittedRevision() != committedRev && (committedRev > 0 || req.GetBaseCommittedRevision() > 0) {
			baseMismatch = true
			return
		}

		// Reject older revisions or a different payload competing at the same active revision.
		if draftRev < activeRev {
			staleReason = "stale solve request discarded because a newer draft revision is active"
			return
		}
		if draftRev == activeRev && sess.activeAttemptID != 0 && sess.activeDraftDigest != payloadDigest {
			staleReason = "conflicting payload at active draft revision rejected; increment draft_revision before editing"
			return
		}

		// Snapshot read-only source paths and allocate a unique solve attempt ID.
		c.nextAttemptID++
		attemptID = c.nextAttemptID
		project = sess.project
		sourceRoot = sess.sourceRoot
		linuxSrc = sess.linuxSourceDir
		linuxTar = sess.linuxTarballDir
		buildrootHostDir = sess.buildrootHostDir

		// Record the incoming draft revision, submitted base revision, payload digest, and pending edits.
		if req.GetWorkspace().SizeVT() != 0 {
			sess.draftWorkspace = req.GetWorkspace().CloneVT()
		}
		draftWS = sess.draftWorkspace.CloneVT()
		sess.activeDraftRevision = draftRev
		sess.activeAttemptID = attemptID
		sess.activeBaseRevision = req.GetBaseCommittedRevision()
		sess.activeDraftDigest = payloadDigest
		sess.pendingEdits = cloneEdits(req.GetEdits())

		// Transition session state to SolveRunning and notify subscribers.
		sess.solveState = &os_workspace.SolveState{
			DraftRevision: draftRev,
			State: &os_workspace.SolveState_Running{
				Running: &os_workspace.SolveRunning{
					Stage:     "resolving-kconfig",
					StartedAt: timestamppb.New(c.now()),
				},
			},
		}
		sess.version++
		broadcast()
	})
	if !found {
		return nil, os_workspace.ErrWorkspaceNotFound
	}

	// Surface a stale baseCommittedRevision as a typed SolveConflict without clobbering active state.
	if baseMismatch {
		return &os_workspace.ResolveDraftResponse{
			SolveState: &os_workspace.SolveState{
				DraftRevision: draftRev,
				State: &os_workspace.SolveState_Conflict{
					Conflict: &os_workspace.SolveConflict{
						ExpectedBaseRevision: req.GetBaseCommittedRevision(),
						ActualHeadRevision:   committedRev,
						Diagnostics: []*os_kconfig.Diagnostic{
							{
								Severity: os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
								Code:     os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_CONFLICTING_EDIT,
								Message:  "base_committed_revision does not match current committed workspace revision",
							},
						},
					},
				},
			},
		}, nil
	}

	// Discard stale or same-revision conflicting requests without touching active state.
	if staleReason != "" {
		return &os_workspace.ResolveDraftResponse{
			SolveState: staleResponseState(draftRev, staleReason, priorResolvedAt, priorResolved),
		}, nil
	}

	// Guarantee that every exit path out of SolveRunning settles to a terminal state
	// bound to (sessionID, attemptID).
	settled := false
	var settleErr error
	defer func() {
		// Settle the active attempt out of SolveRunning if an early error returned.
		if settled {
			return
		}
		msg := "native kconfig solve aborted"
		if settleErr != nil {
			msg = settleErr.Error()
		}
		terminal := &os_workspace.SolveState{
			DraftRevision: draftRev,
			State: &os_workspace.SolveState_Failed{
				Failed: &os_workspace.SolveFailed{Message: msg},
			},
		}
		c.commitSolveStateIfCurrent(sessKey, sessionID, attemptID, draftRev, priorPlan, terminal, priorResolvedAt, priorResolved)
	}()

	// Resolve SkiffOS layer dependencies first and block immediately on cycles or missing layers.
	plan, err := resolveProjectLayers(project, draftWS)
	if err != nil {
		settleErr = err
		return nil, err
	}
	protoPlan := convertLayerPlan(plan)
	if plan.Blocked {
		conflictState := &os_workspace.SolveState{
			DraftRevision: draftRev,
			State: &os_workspace.SolveState_Conflict{
				Conflict: &os_workspace.SolveConflict{
					ExpectedBaseRevision: committedRev,
					ActualHeadRevision:   committedRev,
					Diagnostics:          cloneDiagnostics(plan.Diagnostics),
				},
			},
		}
		settled = true
		applied := c.commitSolveStateIfCurrent(sessKey, sessionID, attemptID, draftRev, protoPlan, conflictState, priorResolvedAt, priorResolved)
		return &os_workspace.ResolveDraftResponse{SolveState: applied}, nil
	}

	// Handle offline or unavailable native Kconfig engine by retaining the prior resolved state.
	if c.engine == nil {
		staleState := &os_workspace.SolveState{
			DraftRevision: draftRev,
			State: &os_workspace.SolveState_Stale{
				Stale: &os_workspace.SolveStale{
					Reason:               "native Kconfig worker is offline; draft preserved locally",
					LastResolvedRevision: priorResolvedAt,
					LastResolved:         priorResolved,
				},
			},
		}
		settled = true
		applied := c.commitSolveStateIfCurrent(sessKey, sessionID, attemptID, draftRev, protoPlan, staleState, priorResolvedAt, priorResolved)
		return &os_workspace.ResolveDraftResponse{SolveState: applied}, nil
	}

	// Allocate a private per-operation temp scratch dir so concurrent solves never collide.
	opScratch, cleanupScratch, err := c.allocOpScratchDir("kconfig-solve")
	if err != nil {
		settleErr = err
		return nil, err
	}
	defer cleanupScratch()

	// Evaluate the requested domains (Buildroot before Linux so Linux receives
	// the exact resolved Buildroot kernel version) outside the broadcast lock.
	catalogKey := plan.PlanDigest + ":" + draftWS.CanonicalDigest()
	domains := orderEvalDomains(req.GetDomains())
	resolved := &os_workspace.SolveResolved{
		LayerPlan: protoPlan,
		CanSave:   true,
	}
	for _, domain := range domains {
		if domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX {
			var matchingBrCat *os_kconfig.DomainCatalog
			c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
				if sess, ok := c.sessions[sessKey]; ok && sess.sessionID == sessionID &&
					sess.catalogKeys[os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT] == catalogKey {
					matchingBrCat = sess.catalogs[os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT]
				}
			})
			linuxVer, brCat, lerr := c.deriveBuildrootLinuxVersion(
				ctx, sourceRoot, opScratch, linuxSrc, linuxTar, draftWS, baseWS, plan, matchingBrCat, resolved.GetBuildroot(),
			)
			if lerr != nil && !errors.Is(lerr, os_kconfig.ErrNativeToolUnavailable) {
				failedState := &os_workspace.SolveState{
					DraftRevision: draftRev,
					State: &os_workspace.SolveState_Failed{
						Failed: &os_workspace.SolveFailed{Message: lerr.Error()},
					},
				}
				settled = true
				applied := c.commitSolveStateIfCurrent(sessKey, sessionID, attemptID, draftRev, protoPlan, failedState, priorResolvedAt, priorResolved)
				return &os_workspace.ResolveDraftResponse{SolveState: applied}, nil
			}
			if brCat != nil {
				c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
					if sess, ok := c.sessions[sessKey]; ok && sess.sessionID == sessionID {
						sess.catalogs[os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT] = brCat.CloneVT()
						sess.catalogKeys[os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT] = catalogKey
					}
				})
			}
			if linuxVer != "" {
				draftWS.LinuxRevision = linuxVer
			}
		}
		domainEdits := filterEditsForDomain(req.GetEdits(), domain)
		evalReq := buildEvaluateRequest(domain, sourceRoot, opScratch, linuxSrc, linuxTar, buildrootHostDir, draftWS, plan, draftRev, domainEdits)
		res, evalErr := c.engine.Evaluate(ctx, evalReq)
		if evalErr != nil {
			if errors.Is(evalErr, os_kconfig.ErrNativeToolUnavailable) {
				staleState := &os_workspace.SolveState{
					DraftRevision: draftRev,
					State: &os_workspace.SolveState_Stale{
						Stale: &os_workspace.SolveStale{
							Reason:               evalErr.Error(),
							LastResolvedRevision: priorResolvedAt,
							LastResolved:         priorResolved,
						},
					},
				}
				settled = true
				applied := c.commitSolveStateIfCurrent(sessKey, sessionID, attemptID, draftRev, protoPlan, staleState, priorResolvedAt, priorResolved)
				return &os_workspace.ResolveDraftResponse{SolveState: applied}, nil
			}
			failedState := &os_workspace.SolveState{
				DraftRevision: draftRev,
				State: &os_workspace.SolveState_Failed{
					Failed: &os_workspace.SolveFailed{
						Message: evalErr.Error(),
					},
				},
			}
			settled = true
			applied := c.commitSolveStateIfCurrent(sessKey, sessionID, attemptID, draftRev, protoPlan, failedState, priorResolvedAt, priorResolved)
			return &os_workspace.ResolveDraftResponse{SolveState: applied}, nil
		}
		if !res.GetRoundtripVerified() || res.GetHasConflicts() {
			resolved.CanSave = false
		}
		switch domain {
		case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT:
			resolved.Buildroot = res
		case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX:
			resolved.Linux = res
		}
	}

	// Commit the resolved result only if (sessionID, attemptID, draftRev) is still active.
	nextState := &os_workspace.SolveState{
		DraftRevision: draftRev,
		State:         &os_workspace.SolveState_Resolved{Resolved: resolved},
	}
	settled = true
	applied := c.commitSolveStateIfCurrent(sessKey, sessionID, attemptID, draftRev, protoPlan, nextState, priorResolvedAt, priorResolved)
	return &os_workspace.ResolveDraftResponse{SolveState: applied}, nil
}

// SaveDraft persists verified minimal override fragments and resolved config
// digests to the Space World with optimistic revision checking while preserving
// any successor draft or re-imported session created while writing.
func (c *AuthoringController) SaveDraft(
	ctx context.Context,
	req *os_workspace.SaveDraftRequest,
) (*os_workspace.SaveDraftResponse, error) {
	// Read the current session identity and verify the active solve permits saving.
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return nil, errors.New("authoring: workspace_key is required")
	}

	// Snapshot the caller's session state and verified solve output under bcast.
	wsKey := strings.TrimSpace(req.GetWorkspaceKey())
	sessKey := sessionKeyFromContext(ctx, wsKey)
	var (
		sessionID       uint64
		attemptID       uint64
		draftRev        uint64
		resolvedBaseRev uint64
		baseWS          *os_workspace.SkiffOSWorkspace
		draftWS         *os_workspace.SkiffOSWorkspace
		resolved        *os_workspace.SolveResolved
		found           bool
	)
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Look up the session and copy its identity and revision state.
		sess, ok := c.sessions[sessKey]
		if !ok {
			return
		}
		found = true
		sessionID = sess.sessionID
		attemptID = sess.activeAttemptID
		draftRev = sess.activeDraftRevision
		resolvedBaseRev = sess.resolvedBaseRevision

		// Snapshot the base, draft, and verified solve state for SaveDraft.
		baseWS = sess.baseWorkspace.CloneVT()
		draftWS = sess.draftWorkspace.CloneVT()
		if sess.solveState != nil && sess.solveState.GetDraftRevision() == req.GetDraftRevision() {
			resolved = sess.solveState.GetResolved().CloneVT()
		}
	})
	if !found {
		return nil, os_workspace.ErrWorkspaceNotFound
	}
	if req.GetDraftRevision() != draftRev {
		return nil, os_workspace.ErrStaleDraftRevision
	}
	if resolved == nil {
		return nil, os_workspace.ErrRoundtripUnverified
	}
	if !resolved.GetCanSave() {
		return nil, os_workspace.ErrUnsavedConflicts
	}

	// Materialize the minimal override fragments and verified digests onto the candidate copy.
	candidate := draftWS.CloneVT()
	if br := resolved.GetBuildroot(); br.SizeVT() != 0 {
		if !br.GetRoundtripVerified() {
			return nil, os_workspace.ErrRoundtripUnverified
		}
		brKey := defaultFragmentKey(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, br.GetFragmentTargetPath())
		candidate.SetOverrideFragment(brKey, br.GetMinimalFragment())
		candidate.BuildrootConfigDigest = br.GetEffectiveConfigDigest()
	}
	if lx := resolved.GetLinux(); lx.SizeVT() != 0 {
		if !lx.GetRoundtripVerified() {
			return nil, os_workspace.ErrRoundtripUnverified
		}
		lxKey := defaultFragmentKey(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, lx.GetFragmentTargetPath())
		candidate.SetOverrideFragment(lxKey, lx.GetMinimalFragment())
		candidate.LinuxConfigDigest = lx.GetEffectiveConfigDigest()
		if rev := strings.TrimSpace(lx.GetSourcePin().GetRevision()); rev != "" {
			candidate.LinuxRevision = rev
		}
	}

	// Compute the exact candidate revision and digest from the resolved draft's base.
	expectedRev := req.GetExpectedCommittedRevision()
	candidate.DraftRevision = resolvedBaseRev + 1
	candidate.BaseRevisionDigest = candidate.CanonicalDigest()

	// Enforce expected_committed_revision == resolvedBaseRev and commit atomically against resolvedBaseRev.
	if c.worldState != nil {
		headWS, exists, err := os_workspace.ReadWorkspace(ctx, c.worldState, wsKey)
		if err != nil {
			return nil, errors.Wrap(err, "read workspace head")
		}
		var actualRev uint64
		if exists && headWS != nil {
			actualRev = headWS.GetDraftRevision()
		}
		if expectedRev != resolvedBaseRev || actualRev != resolvedBaseRev {
			return c.reportSaveConflict(sessKey, sessionID, attemptID, draftRev, resolvedBaseRev, actualRev, baseWS, candidate, headWS), nil
		}

		// Commit atomically against the submitted base revision without adopting any post-write competitor readback.
		op := os_workspace.NewSaveWorkspaceOp(wsKey, resolvedBaseRev, candidate, c.now())
		if _, _, err := c.worldState.ApplyWorldOp(ctx, op, c.sender); err != nil {
			if errors.Is(err, os_workspace.ErrRevisionConflict) {
				return c.handleSaveRaceConflict(ctx, sessKey, sessionID, attemptID, draftRev, resolvedBaseRev, baseWS, candidate)
			}
			return nil, errors.Wrap(err, "apply save workspace op")
		}
	} else if expectedRev != resolvedBaseRev {
		return c.reportSaveConflict(sessKey, sessionID, attemptID, draftRev, resolvedBaseRev, expectedRev, baseWS, candidate, baseWS), nil
	}

	// Update committed metadata on the matching session while keeping any
	// successor draft or re-imported session completely intact.
	var snap *os_workspace.WorkspaceAuthoringState
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Leave a re-imported session untouched and return the submitted snapshot.
		sess, ok := c.sessions[sessKey]
		if !ok || sess.sessionID != sessionID {
			snap = &os_workspace.WorkspaceAuthoringState{
				WorkspaceKey:        wsKey,
				Workspace:           candidate.CloneVT(),
				CommittedRevision:   candidate.GetDraftRevision(),
				ActiveDraftRevision: draftRev,
				UpstreamClean:       true,
			}
			return
		}

		// Advance committed metadata monotonically without adopting any competitor readback.
		if candidate.GetDraftRevision() > sess.committedRevision {
			sess.baseWorkspace = candidate.CloneVT()
			sess.committedRevision = candidate.GetDraftRevision()
		}

		// Replace draftWorkspace only when no successor draft superseded this attempt.
		if sess.activeAttemptID == attemptID && sess.activeDraftRevision == draftRev {
			sess.draftWorkspace = candidate.CloneVT()
			sess.pendingEdits = nil
			if sess.activeDraftRevision < candidate.GetDraftRevision() {
				sess.activeDraftRevision = candidate.GetDraftRevision()
			}
		}

		// Broadcast the updated session snapshot to all watchers.
		sess.version++
		snap = sess.snapshot()
		broadcast()
	})
	return &os_workspace.SaveDraftResponse{
		Saved: true,
		State: snap,
	}, nil
}

// SyncCommittedWorkspace advances an existing session's committed World head
// monotonically when an external writer (such as ApplyProviderSelection or a
// remote peer) commits a newer revision with unchanged source pins. Active
// unsaved drafts and in-flight solves stay intact so stale edits remain fenced
// while subsequent resolves against the new committed head succeed.
func (c *AuthoringController) SyncCommittedWorkspace(
	wsKey string,
	saved *os_workspace.SkiffOSWorkspace,
) bool {
	return c.SyncCommittedWorkspaceFor(context.Background(), wsKey, saved)
}

// SyncCommittedWorkspaceFor advances the caller-scoped session's committed
// World head monotonically without disturbing other callers' isolated drafts.
func (c *AuthoringController) SyncCommittedWorkspaceFor(
	ctx context.Context,
	wsKey string,
	saved *os_workspace.SkiffOSWorkspace,
) bool {
	// Require a valid controller, workspace key, and positive committed revision.
	if c == nil || saved == nil {
		return false
	}
	sessKey := sessionKeyFromContext(ctx, wsKey)
	newRev := saved.GetDraftRevision()
	if sessKey.wsKey == "" || newRev == 0 {
		return false
	}

	// Snapshot the immutable project handle when the session trails newRev.
	var (
		sessionID uint64
		project   *os_kconfig.SkiffOSProject
		needsSync bool
	)
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Check whether the session exists and lags behind newRev.
		sess, ok := c.sessions[sessKey]
		if !ok || newRev <= sess.committedRevision {
			return
		}
		sessionID = sess.sessionID
		project = sess.project
		needsSync = true
	})
	if !needsSync {
		return false
	}

	// Recompute the layer plan outside the lock from the immutable project catalog.
	var protoPlan *os_workspace.LayerPlan
	if project != nil {
		if plan, err := resolveProjectLayers(project, saved); err == nil {
			protoPlan = convertLayerPlan(plan)
		}
	}

	// Advance committed metadata monotonically while preserving any active draft.
	synced := false
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Re-verify session identity and detect any active local draft or in-flight solve.
		sess, ok := c.sessions[sessKey]
		if !ok || sess.sessionID != sessionID || newRev <= sess.committedRevision {
			return
		}
		inFlight := sess.solveState != nil && sess.solveState.GetRunning() != nil
		hasUnsavedDraft := inFlight ||
			len(sess.pendingEdits) > 0 ||
			(sess.baseWorkspace != nil && sess.draftWorkspace != nil &&
				sess.draftWorkspace.CanonicalDigest() != sess.baseWorkspace.CanonicalDigest())

		// Advance committed head and refresh clean sessions without touching active drafts.
		sess.baseWorkspace = saved.CloneVT()
		sess.committedRevision = newRev
		if !hasUnsavedDraft {
			sess.draftWorkspace = saved.CloneVT()
			if protoPlan != nil {
				sess.layerPlan = protoPlan.CloneVT()
			}
			sess.activeAttemptID = 0
			sess.activeDraftDigest = ""
			sess.pendingEdits = nil
			sess.solveState = &os_workspace.SolveState{
				DraftRevision: sess.activeDraftRevision,
				State:         &os_workspace.SolveState_Idle{Idle: &os_workspace.SolveIdle{}},
			}
		}
		sess.version++
		synced = true
		broadcast()
	})
	return synced
}

// WatchAuthoringState streams WorkspaceAuthoringState snapshots whenever the
// target workspace session changes.
func (c *AuthoringController) WatchAuthoringState(
	req *os_workspace.WatchAuthoringStateRequest,
	strm os_workspace.SRPCWorkspaceAuthoringService_WatchAuthoringStateStream,
) error {
	// Require a workspace key before subscribing to broadcast notifications.
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return errors.New("authoring: workspace_key is required")
	}
	ctx := strm.Context()
	sessKey := sessionKeyFromContext(ctx, req.GetWorkspaceKey())
	var lastSessionID uint64
	var lastVersion uint64

	// Snapshot state and wait channel in one HoldLock, then emit outside the lock.
	for {
		var snap *os_workspace.WorkspaceAuthoringState
		var waitCh <-chan struct{}
		c.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			waitCh = getWaitCh()
			if sess, ok := c.sessions[sessKey]; ok && (sess.sessionID != lastSessionID || sess.version != lastVersion) {
				lastSessionID = sess.sessionID
				lastVersion = sess.version
				snap = sess.snapshot()
			}
		})
		if snap != nil {
			if err := strm.Send(snap); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-waitCh:
		}
	}
}

// ReopenAndVerify reads a saved os/workspace object from the World, regenerates
// Buildroot and Linux configs cleanly from its saved minimal override fragments
// inside a private per-call temp directory, and verifies that both digests
// match the persisted digests identically.
func (c *AuthoringController) ReopenAndVerify(
	ctx context.Context,
	workspaceKey string,
	sourceRoot string,
	extraConfigRoots []string,
) (*os_workspace.SolveResolved, error) {
	// Require a World store and Kconfig engine to reopen and verify.
	if c.worldState == nil {
		return nil, errors.New("authoring: world store is required to reopen workspace")
	}
	if c.engine == nil {
		return nil, os_kconfig.ErrNativeToolUnavailable
	}
	stored, exists, err := os_workspace.ReadWorkspace(ctx, c.worldState, workspaceKey)
	if err != nil {
		return nil, err
	}
	if !exists || stored == nil {
		return nil, os_workspace.ErrWorkspaceNotFound
	}

	// Re-import the read-only project and resolve its layer plan.
	project, err := os_kconfig.LoadSkiffOSProject(sourceRoot, extraConfigRoots)
	if err != nil {
		return nil, err
	}
	plan, err := resolveProjectLayers(project, stored)
	if err != nil {
		return nil, err
	}
	if plan.Blocked {
		return nil, os_kconfig.ErrDependencyCycle
	}

	// Allocate a private per-call temp directory so reopen never collides with active solves.
	opScratch, cleanupScratch, err := c.allocOpScratchDir("kconfig-reopen")
	if err != nil {
		return nil, err
	}
	defer cleanupScratch()

	// Regenerate Buildroot and Linux configs cleanly from the saved minimal fragments.
	brReq := buildEvaluateRequest(
		os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		sourceRoot,
		opScratch,
		c.linuxSourceDir,
		c.linuxTarballDir,
		c.buildrootHostDir,
		stored,
		plan,
		stored.GetDraftRevision(),
		nil,
	)
	brRes, err := c.engine.Evaluate(ctx, brReq)
	if err != nil {
		return nil, errors.Wrap(err, "reopen buildroot")
	}
	reopenWS := stored.CloneVT()
	if linuxVer, _, lerr := c.deriveBuildrootLinuxVersion(
		ctx, sourceRoot, opScratch, c.linuxSourceDir, c.linuxTarballDir, reopenWS, stored, plan, nil, brRes,
	); lerr == nil && linuxVer != "" {
		reopenWS.LinuxRevision = linuxVer
	}
	lxReq := buildEvaluateRequest(
		os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		sourceRoot,
		opScratch,
		c.linuxSourceDir,
		c.linuxTarballDir,
		c.buildrootHostDir,
		reopenWS,
		plan,
		stored.GetDraftRevision(),
		nil,
	)
	lxRes, err := c.engine.Evaluate(ctx, lxReq)
	if err != nil {
		return nil, errors.Wrap(err, "reopen linux")
	}

	// Verify exact digest equality against the saved workspace digests.
	if stored.GetBuildrootConfigDigest() != "" && brRes.GetEffectiveConfigDigest() != stored.GetBuildrootConfigDigest() {
		return nil, errors.Wrapf(
			os_kconfig.ErrRoundtripMismatch,
			"buildroot reopen digest %s != saved %s",
			brRes.GetEffectiveConfigDigest(),
			stored.GetBuildrootConfigDigest(),
		)
	}
	if stored.GetLinuxConfigDigest() != "" && lxRes.GetEffectiveConfigDigest() != stored.GetLinuxConfigDigest() {
		return nil, errors.Wrapf(
			os_kconfig.ErrRoundtripMismatch,
			"linux reopen digest %s != saved %s",
			lxRes.GetEffectiveConfigDigest(),
			stored.GetLinuxConfigDigest(),
		)
	}
	return &os_workspace.SolveResolved{
		LayerPlan: convertLayerPlan(plan),
		Buildroot: brRes,
		Linux:     lxRes,
		CanSave:   brRes.GetRoundtripVerified() && lxRes.GetRoundtripVerified() && !brRes.GetHasConflicts() && !lxRes.GetHasConflicts(),
	}, nil
}

// allocOpScratchDir creates a private per-operation temporary directory under
// c.scratchRoot and returns a cleanup callback removing only that owned subtree.
func (c *AuthoringController) allocOpScratchDir(prefix string) (string, func(), error) {
	// Keep empty scratch path for purely in-memory fixture engines.
	if strings.TrimSpace(c.scratchRoot) == "" {
		return "", func() {}, nil
	}

	// Ensure the trusted parent directory exists and allocate a unique temp child.
	if err := os.MkdirAll(c.scratchRoot, 0o755); err != nil {
		return "", func() {}, errors.Wrap(err, "create scratch parent dir")
	}
	dir, err := os.MkdirTemp(c.scratchRoot, prefix+"-*")
	if err != nil {
		return "", func() {}, errors.Wrap(err, "create private op scratch dir")
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// commitSolveStateIfCurrent applies nextState only when (sessionID, attemptID,
// draftRev) still matches the active session; superseded results are discarded.
func (c *AuthoringController) commitSolveStateIfCurrent(
	sessKey authoringSessionKey,
	sessionID uint64,
	attemptID uint64,
	draftRev uint64,
	plan *os_workspace.LayerPlan,
	nextState *os_workspace.SolveState,
	priorResolvedAt uint64,
	priorResolved *os_workspace.SolveResolved,
) *os_workspace.SolveState {
	var out *os_workspace.SolveState
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Commit nextState only if the exact session incarnation and solve attempt still own the draft.
		sess, ok := c.sessions[sessKey]
		if !ok || sess.sessionID != sessionID {
			out = staleResponseState(draftRev, "stale solve response discarded because session was re-imported", priorResolvedAt, priorResolved)
			return
		}
		if sess.activeAttemptID != attemptID || draftRev < sess.activeDraftRevision {
			out = staleResponseState(draftRev, "stale solve response discarded because a newer draft attempt is active", priorResolvedAt, priorResolved)
			return
		}

		// Record the committed solve state and bind its validated base revision for SaveDraft.
		sess.layerPlan = plan.CloneVT()
		sess.solveState = nextState.CloneVT()
		if nextState.GetResolved() != nil {
			sess.resolvedBaseRevision = sess.activeBaseRevision
		}
		sess.version++
		out = sess.solveState.CloneVT()
		broadcast()
	})
	return out
}

// reportSaveConflict builds a SaveDraftResponse carrying three-way conflicts
// while leaving any newer session or successor draft untouched.
func (c *AuthoringController) reportSaveConflict(
	sessKey authoringSessionKey,
	sessionID uint64,
	attemptID uint64,
	draftRev uint64,
	expectedRev uint64,
	actualRev uint64,
	baseWS *os_workspace.SkiffOSWorkspace,
	candidate *os_workspace.SkiffOSWorkspace,
	headWS *os_workspace.SkiffOSWorkspace,
) *os_workspace.SaveDraftResponse {
	// Compute deterministic three-way conflicts and conflict state.
	conflicts := os_workspace.DetectConflicts(baseWS, candidate, headWS)
	conflictDiag := &os_kconfig.Diagnostic{
		Severity: os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_ERROR,
		Code:     os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_CONFLICTING_EDIT,
		Message:  "workspace head advanced while draft was open; resolve conflicts before saving",
	}
	conflictState := &os_workspace.SolveState{
		DraftRevision: draftRev,
		State: &os_workspace.SolveState_Conflict{
			Conflict: &os_workspace.SolveConflict{
				ExpectedBaseRevision: expectedRev,
				ActualHeadRevision:   actualRev,
				Conflicts:            conflicts,
				Diagnostics:          []*os_kconfig.Diagnostic{conflictDiag},
			},
		},
	}

	// Update session only if this session incarnation and attempt are still active.
	var snap *os_workspace.WorkspaceAuthoringState
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Leave a re-imported session untouched and return the conflict state directly.
		sess, ok := c.sessions[sessKey]
		if !ok || sess.sessionID != sessionID {
			snap = &os_workspace.WorkspaceAuthoringState{
				WorkspaceKey:        sessKey.wsKey,
				Workspace:           candidate.CloneVT(),
				CommittedRevision:   actualRev,
				ActiveDraftRevision: draftRev,
				SolveState:          conflictState,
				UpstreamClean:       true,
			}
			return
		}
		if actualRev > sess.committedRevision {
			if headWS != nil {
				sess.baseWorkspace = headWS.CloneVT()
			}
			sess.committedRevision = actualRev
		}
		if sess.activeAttemptID == attemptID && sess.activeDraftRevision == draftRev {
			sess.solveState = conflictState.CloneVT()
		}
		sess.version++
		snap = sess.snapshot()
		broadcast()
	})
	return &os_workspace.SaveDraftResponse{
		Saved: false,
		State: snap,
	}
}

// handleSaveRaceConflict reports a SaveWorkspaceOp optimistic concurrency race
// as a typed SolveConflict response.
func (c *AuthoringController) handleSaveRaceConflict(
	ctx context.Context,
	sessKey authoringSessionKey,
	sessionID uint64,
	attemptID uint64,
	draftRev uint64,
	expectedRev uint64,
	baseWS *os_workspace.SkiffOSWorkspace,
	candidate *os_workspace.SkiffOSWorkspace,
) (*os_workspace.SaveDraftResponse, error) {
	// Read the latest committed head and compute three-way conflicts.
	headWS, _, err := os_workspace.ReadWorkspace(ctx, c.worldState, sessKey.wsKey)
	if err != nil {
		return nil, err
	}
	return c.reportSaveConflict(sessKey, sessionID, attemptID, draftRev, expectedRev, headWS.GetDraftRevision(), baseWS, candidate, headWS), nil
}

// requireSession returns a shallow copy of the caller's workspace session or ErrWorkspaceNotFound.
func (c *AuthoringController) requireSession(ctx context.Context, wsKey string) (*workspaceSession, error) {
	// Look up the caller-scoped session under the broadcast lock.
	var found *workspaceSession
	sessKey := sessionKeyFromContext(ctx, wsKey)
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if sess, ok := c.sessions[sessKey]; ok {
			cp := *sess
			found = &cp
		}
	})
	if found == nil {
		return nil, os_workspace.ErrWorkspaceNotFound
	}
	return found, nil
}

// computeDraftPayloadDigest hashes the proposed workspace and explicit edits so
// two different payloads competing at the same draft revision are distinguished.
func computeDraftPayloadDigest(ws *os_workspace.SkiffOSWorkspace, edits []*os_kconfig.KconfigEdit) string {
	// Include the workspace's canonical digest and every normalized edit intent.
	var sb strings.Builder
	sb.WriteString("ws=" + ws.CanonicalDigest() + "\n")
	for _, edit := range edits {
		if edit == nil {
			continue
		}
		sb.WriteString(edit.GetDomain().String())
		sb.WriteByte('|')
		sb.WriteString(edit.GetSymbolName())
		sb.WriteByte('|')
		sb.WriteString(edit.GetValue())
		sb.WriteByte('|')
		sb.WriteString(strconv.FormatBool(edit.GetReset_()))
		sb.WriteByte('|')
		sb.WriteString(edit.GetTargetLayer())
		sb.WriteByte('\n')
	}
	return os_kconfig.DigestString(sb.String())
}

// resolveProjectLayers converts workspace layer definitions into SkiffOS
// LayerSpec entries and runs project.ResolveLayers.
func resolveProjectLayers(
	project *os_kconfig.SkiffOSProject,
	ws *os_workspace.SkiffOSWorkspace,
) (*os_kconfig.ResolvedSkiffPlan, error) {
	// Collect board and ordered layer specs without duplicating the board when listed first.
	specs := make([]os_kconfig.LayerSpec, 0, len(ws.GetLayers())+1)
	seen := make(map[string]struct{}, len(ws.GetLayers())+1)
	if board := strings.TrimSpace(ws.GetBoard()); board != "" {
		hasBoardInLayers := false
		for _, layer := range ws.GetLayers() {
			if strings.TrimSpace(layer.GetName()) == board {
				hasBoardInLayers = true
				break
			}
		}
		if !hasBoardInLayers {
			specs = append(specs, os_kconfig.LayerSpec{Name: board})
			seen[board] = struct{}{}
		}
	}
	for _, layer := range ws.GetLayers() {
		name := strings.TrimSpace(layer.GetName())
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		specs = append(specs, os_kconfig.LayerSpec{
			Name:                name,
			SourceObjectKey:     layer.GetSourceObjectKey(),
			SourceRevision:      layer.GetSourceRevision(),
			Subpath:             layer.GetSubpath(),
			AddedDependencies:   slices.Clone(layer.GetAddedDependencies()),
			RemovedDependencies: slices.Clone(layer.GetRemovedDependencies()),
		})
	}
	return project.ResolveLayers(specs, ws.GetSkiffWorkspaceName())
}

// buildEvaluateRequest constructs a pinned os_kconfig.EvaluateRequest for one
// domain from the workspace and resolved SkiffOS layer plan.
func buildEvaluateRequest(
	domain os_kconfig.KconfigDomain,
	sourceRoot string,
	scratchDir string,
	linuxSrc string,
	linuxTar string,
	buildrootHostDir string,
	ws *os_workspace.SkiffOSWorkspace,
	plan *os_kconfig.ResolvedSkiffPlan,
	draftRev uint64,
	edits []*os_kconfig.KconfigEdit,
) *os_kconfig.EvaluateRequest {
	// Locate any saved override fragment for this domain in the workspace list.
	targetPath := defaultFragmentKey(domain, "")
	existing := ws.GetOverrideFragment(targetPath)
	if existing == "" {
		existing = findSavedFragment(ws.GetOverrideFragments(), domain)
	}

	// Populate the source pin for the target domain.
	pin := &os_kconfig.SourcePin{
		SourceId: "buildroot",
		Revision: ws.GetBuildrootRevision(),
		Arch:     inferArch(ws.GetBoard(), ws.GetLayers()),
	}
	if domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX {
		pin.SourceId = "linux"
		pin.Revision = ws.GetLinuxRevision()
	}
	return &os_kconfig.EvaluateRequest{
		Domain:                   domain,
		SourceRoot:               sourceRoot,
		ScratchDir:               scratchDir,
		WorkspaceName:            ws.GetSkiffWorkspaceName(),
		Arch:                     pin.Arch,
		LinuxSourceDir:           linuxSrc,
		LinuxTarballDir:          linuxTar,
		BuildrootHostDir:         buildrootHostDir,
		Layers:                   plan.BuildFragmentLayers(domain),
		BuildrootLayers:          plan.BuildFragmentLayers(os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT),
		BuildrootExternalDirs:    plan.BuildrootExternalDirs(),
		BuildrootPatchesDirs:     plan.BuildrootPatchesDirs(),
		KernelPatchesDirs:        plan.KernelPatchesDirs(),
		UbootPatchesDirs:         plan.UbootPatchesDirs(),
		RootOverlayDirs:          plan.RootOverlayDirs(),
		TargetOptimization:       plan.TargetOptimizationFlags(),
		DraftRevision:            draftRev,
		Edits:                    cloneEdits(edits),
		ExistingOverrideFragment: existing,
		FragmentTargetPath:       targetPath,
		SourcePin:                pin,
	}
}

// orderEvalDomains returns the requested domains with Buildroot ordered before
// Linux so Linux evaluation always receives the resolved Buildroot kernel pin.
func orderEvalDomains(requested []os_kconfig.KconfigDomain) []os_kconfig.KconfigDomain {
	if len(requested) == 0 {
		return []os_kconfig.KconfigDomain{
			os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
			os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		}
	}
	out := slices.Clone(requested)
	slices.SortStableFunc(out, func(a, b os_kconfig.KconfigDomain) int {
		if a == b {
			return 0
		}
		if a == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT {
			return -1
		}
		if b == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT {
			return 1
		}
		return 0
	})
	return out
}

// deriveBuildrootLinuxVersion resolves the exact Linux kernel version from
// Buildroot's resolved scratch .config, resolution changes, cached catalog,
// exact committed digest match, or a fresh Buildroot Catalog fallback.
func (c *AuthoringController) deriveBuildrootLinuxVersion(
	ctx context.Context,
	sourceRoot string,
	opScratch string,
	linuxSrc string,
	linuxTar string,
	ws *os_workspace.SkiffOSWorkspace,
	baseWS *os_workspace.SkiffOSWorkspace,
	plan *os_kconfig.ResolvedSkiffPlan,
	cachedBrCat *os_kconfig.DomainCatalog,
	brRes *os_kconfig.DomainResolution,
) (string, *os_kconfig.DomainCatalog, error) {
	// Prefer the exact Buildroot .config written by this operation's Evaluate(BUILDROOT) pass.
	if brRes != nil {
		if ver := readBuildrootLinuxVersionFromScratch(opScratch); ver != "" {
			return ver, nil, nil
		}
		if editedVer := deriveLinuxVersionFromSymbols(brRes.GetChangedSymbols()); editedVer != "" {
			return editedVer, nil, nil
		}
	}

	// Next check the cached Buildroot catalog for the current layer plan and draft digest.
	if cachedBrCat != nil {
		if ver := deriveLinuxVersionFromSymbols(cachedBrCat.GetSymbols()); ver != "" {
			return ver, nil, nil
		}
		return strings.TrimSpace(ws.GetLinuxRevision()), nil, nil
	}

	// Reuse the trusted committed LinuxRevision only when the resolved Buildroot
	// effective config digest matches the trusted committed BuildrootConfigDigest.
	if brRes != nil && baseWS != nil {
		brDigest := strings.TrimSpace(brRes.GetEffectiveConfigDigest())
		baseDigest := strings.TrimSpace(baseWS.GetBuildrootConfigDigest())
		baseLinux := strings.TrimSpace(baseWS.GetLinuxRevision())
		if brDigest != "" && brDigest == baseDigest && baseLinux != "" {
			return baseLinux, nil, nil
		}
	}

	// Otherwise resolve the Buildroot baseline catalog once in opScratch to read BR2_LINUX_KERNEL_VERSION.
	if c.engine == nil {
		return strings.TrimSpace(ws.GetLinuxRevision()), nil, nil
	}
	brReq := buildEvaluateRequest(
		os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		sourceRoot,
		opScratch,
		linuxSrc,
		linuxTar,
		c.buildrootHostDir,
		ws,
		plan,
		0,
		nil,
	)
	brCat, err := c.engine.Catalog(ctx, brReq)
	if err != nil {
		return "", nil, err
	}
	if ver := deriveLinuxVersionFromSymbols(brCat.GetSymbols()); ver != "" {
		return ver, brCat, nil
	}
	return strings.TrimSpace(ws.GetLinuxRevision()), brCat, nil
}

// readBuildrootLinuxVersionFromScratch reads BR2_LINUX_KERNEL_* assignments
// directly from opScratch/buildroot/edited-out/.config when produced by the
// native Buildroot evaluator in the same operation.
func readBuildrootLinuxVersionFromScratch(opScratch string) string {
	// Read the resolved Buildroot .config written by Evaluate(BUILDROOT) if present.
	if strings.TrimSpace(opScratch) == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(opScratch, "buildroot", "edited-out", ".config"))
	if err != nil {
		return ""
	}
	var version, customEnabled, customVal, sourceVer string
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"`)
		switch strings.TrimSpace(k) {
		case "BR2_LINUX_KERNEL_VERSION":
			version = v
		case "BR2_LINUX_KERNEL_CUSTOM_VERSION":
			customEnabled = v
		case "BR2_LINUX_KERNEL_CUSTOM_VERSION_VALUE":
			customVal = v
		case "BR2_LINUX_KERNEL_SOURCE_VERSION":
			sourceVer = v
		}
	}
	if version != "" && version != "custom" {
		return version
	}
	if customEnabled == "y" && customVal != "" {
		return customVal
	}
	return sourceVer
}

// deriveLinuxVersionFromSymbols extracts the resolved Linux kernel version from
// Buildroot Kconfig SymbolEntry records.
func deriveLinuxVersionFromSymbols(entries []*os_kconfig.SymbolEntry) string {
	// Scan Buildroot kernel version symbols from the catalog or diff slice.
	var version, customEnabled, customVal, sourceVer string
	for _, entry := range entries {
		switch entry.GetName() {
		case "BR2_LINUX_KERNEL_VERSION":
			version = strings.TrimSpace(entry.GetEffectiveValue())
		case "BR2_LINUX_KERNEL_CUSTOM_VERSION":
			customEnabled = strings.TrimSpace(entry.GetEffectiveValue())
		case "BR2_LINUX_KERNEL_CUSTOM_VERSION_VALUE":
			customVal = strings.TrimSpace(entry.GetEffectiveValue())
		case "BR2_LINUX_KERNEL_SOURCE_VERSION":
			sourceVer = strings.TrimSpace(entry.GetEffectiveValue())
		}
	}

	// Prefer concrete BR2_LINUX_KERNEL_VERSION, then custom or probed source versions.
	if version != "" && version != "custom" {
		return version
	}
	if customEnabled == "y" && customVal != "" {
		return customVal
	}
	if sourceVer != "" {
		return sourceVer
	}
	return ""
}

// convertLayerPlan maps os_kconfig.ResolvedSkiffPlan into the protobuf LayerPlan.
func convertLayerPlan(plan *os_kconfig.ResolvedSkiffPlan) *os_workspace.LayerPlan {
	if plan == nil {
		return nil
	}
	layers := make([]*os_workspace.ResolvedLayer, 0, len(plan.EffectiveLayers))
	for _, layer := range plan.EffectiveLayers {
		brFiles := make([]string, 0, len(layer.BuildrootFragments))
		for _, f := range layer.BuildrootFragments {
			brFiles = append(brFiles, f.RelPath)
		}
		kFiles := make([]string, 0, len(layer.KernelFragments))
		for _, f := range layer.KernelFragments {
			kFiles = append(kFiles, f.RelPath)
		}
		layers = append(layers, &os_workspace.ResolvedLayer{
			Name:               layer.Name,
			Role:               originToLayerRole(layer.Origin),
			EffectiveOrder:     layer.EffectiveOrder,
			SourceObjectKey:    layer.SourceObjectKey,
			SourceRevision:     layer.SourceRevision,
			Subpath:            layer.Subpath,
			Description:        layer.Description,
			DirectDependencies: slices.Clone(layer.DirectDependencies),
			RequiredBy:         slices.Clone(layer.RequiredBy),
			BuildrootFragments: brFiles,
			KernelFragments:    kFiles,
			HasBuildrootExt:    layer.HasBuildrootExt,
			HasRootOverlay:     layer.HasRootOverlay,
		})
	}
	return &os_workspace.LayerPlan{
		RequestedLayers: slices.Clone(plan.RequestedLayers),
		EffectiveLayers: layers,
		Diagnostics:     cloneDiagnostics(plan.Diagnostics),
		Blocked:         plan.Blocked,
		PlanDigest:      plan.PlanDigest,
	}
}

// collectAvailableLayers converts all discovered SkiffOSProject layers into
// sorted ResolvedLayer metadata records for ImportProjectResponse.
func collectAvailableLayers(project *os_kconfig.SkiffOSProject) []*os_workspace.ResolvedLayer {
	layers := project.AvailableLayers()
	out := make([]*os_workspace.ResolvedLayer, 0, len(layers))
	for _, layer := range layers {
		out = append(out, &os_workspace.ResolvedLayer{
			Name:               layer.Name,
			Role:               os_workspace.LayerRole_LAYER_ROLE_REQUESTED,
			Subpath:            layer.Subpath,
			Description:        layer.Description,
			DirectDependencies: slices.Clone(layer.Dependencies),
			HasBuildrootExt:    layer.HasBuildrootExt,
			HasRootOverlay:     layer.HasRootOverlay,
		})
	}
	return out
}

// originToLayerRole maps a Kconfig ValueOrigin to its SkiffOS LayerRole.
func originToLayerRole(origin os_kconfig.ValueOrigin) os_workspace.LayerRole {
	switch origin {
	case os_kconfig.ValueOrigin_VALUE_ORIGIN_BASE_PRE:
		return os_workspace.LayerRole_LAYER_ROLE_BASE_PRE
	case os_kconfig.ValueOrigin_VALUE_ORIGIN_DEPENDENCY:
		return os_workspace.LayerRole_LAYER_ROLE_DEPENDENCY
	case os_kconfig.ValueOrigin_VALUE_ORIGIN_LAYER:
		return os_workspace.LayerRole_LAYER_ROLE_REQUESTED
	case os_kconfig.ValueOrigin_VALUE_ORIGIN_REPO_OVERRIDE:
		return os_workspace.LayerRole_LAYER_ROLE_REPO_OVERRIDE
	case os_kconfig.ValueOrigin_VALUE_ORIGIN_WORKSPACE_OVERRIDE:
		return os_workspace.LayerRole_LAYER_ROLE_WORKSPACE_OVERRIDE
	case os_kconfig.ValueOrigin_VALUE_ORIGIN_BASE_POST:
		return os_workspace.LayerRole_LAYER_ROLE_BASE_POST
	default:
		return os_workspace.LayerRole_LAYER_ROLE_UNKNOWN
	}
}

// staleResponseState constructs a SolveStale state with reason and retained
// prior resolved state.
func staleResponseState(
	draftRev uint64,
	reason string,
	priorResolvedAt uint64,
	priorResolved *os_workspace.SolveResolved,
) *os_workspace.SolveState {
	return &os_workspace.SolveState{
		DraftRevision: draftRev,
		State: &os_workspace.SolveState_Stale{
			Stale: &os_workspace.SolveStale{
				Reason:               reason,
				LastResolvedRevision: priorResolvedAt,
				LastResolved:         priorResolved.CloneVT(),
			},
		},
	}
}

// defaultFragmentKey returns the canonical override_fragments path for domain.
func defaultFragmentKey(domain os_kconfig.KconfigDomain, targetPath string) string {
	if strings.TrimSpace(targetPath) != "" {
		return strings.TrimSpace(targetPath)
	}
	switch domain {
	case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX:
		return "kernel/override"
	case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT:
		return "buildroot/override"
	default:
		return "override"
	}
}

// findSavedFragment looks up any saved override fragment matching domain's prefix.
func findSavedFragment(fragments []*os_workspace.WorkspaceOverrideFragment, domain os_kconfig.KconfigDomain) string {
	prefix := "buildroot/"
	if domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX {
		prefix = "kernel/"
	}
	for _, frag := range fragments {
		if strings.HasPrefix(strings.TrimSpace(frag.GetPath()), prefix) {
			return frag.GetContent()
		}
	}
	return ""
}

// filterEditsForDomain returns cloned edits targeting domain.
func filterEditsForDomain(edits []*os_kconfig.KconfigEdit, domain os_kconfig.KconfigDomain) []*os_kconfig.KconfigEdit {
	var out []*os_kconfig.KconfigEdit
	for _, edit := range edits {
		if edit != nil && edit.GetDomain() == domain {
			out = append(out, edit.CloneVT())
		}
	}
	return out
}

// cloneEdits returns a deep clone of edits.
func cloneEdits(edits []*os_kconfig.KconfigEdit) []*os_kconfig.KconfigEdit {
	out := make([]*os_kconfig.KconfigEdit, len(edits))
	for i, edit := range edits {
		out[i] = edit.CloneVT()
	}
	return out
}

// cloneDiagnostics returns a deep clone of diags.
func cloneDiagnostics(diags []*os_kconfig.Diagnostic) []*os_kconfig.Diagnostic {
	out := make([]*os_kconfig.Diagnostic, len(diags))
	for i, d := range diags {
		out[i] = d.CloneVT()
	}
	return out
}

// inferArch derives a Linux ARCH string from the workspace board or layers.
func inferArch(board string, layers []*os_workspace.SkiffOSLayer) string {
	// Collect lowercase board and layer names in preference order.
	candidates := make([]string, 0, len(layers)+1)
	candidates = append(candidates, strings.ToLower(board))
	for _, l := range layers {
		candidates = append(candidates, strings.ToLower(l.GetName()))
	}

	// Match the first architecture keyword or default to x86_64.
	for _, name := range candidates {
		switch {
		case strings.Contains(name, "pi/4"), strings.Contains(name, "arm64"), strings.Contains(name, "aarch64"):
			return "arm64"
		case strings.Contains(name, "riscv"):
			return "riscv"
		case strings.Contains(name, "intel/"), strings.Contains(name, "x64"), strings.Contains(name, "x86"):
			return "x86_64"
		}
	}
	return "x86_64"
}

// readGitRevision reads a repository or submodule HEAD commit SHA from .git
// without invoking git or writing to the checkout.
func readGitRevision(dir string) string {
	// Resolve .git whether it is a directory or a gitdir file (for submodules).
	gitPath := filepath.Join(dir, ".git")
	info, err := os.Stat(gitPath)
	if err != nil {
		return ""
	}
	gitDir := gitPath
	if !info.IsDir() {
		raw, rerr := os.ReadFile(gitPath)
		if rerr != nil {
			return ""
		}
		line := strings.TrimSpace(string(raw))
		if target, ok := strings.CutPrefix(line, "gitdir:"); ok {
			target = strings.TrimSpace(target)
			if !filepath.IsAbs(target) {
				target = filepath.Join(dir, target)
			}
			gitDir = target
		}
	}

	// Open gitDir as an os.Root so HEAD and symbolic ref reads cannot escape it.
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return ""
	}
	defer root.Close()
	headBytes, err := root.ReadFile("HEAD")
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(headBytes))
	refName, isRef := strings.CutPrefix(head, "ref:")
	if !isRef {
		return head
	}

	// Follow the symbolic ref target safely inside the git directory root.
	cleanRef := filepath.Clean(filepath.FromSlash(strings.TrimSpace(refName)))
	refBytes, err := root.ReadFile(cleanRef)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(refBytes))
}

// _ is a type assertion.
var _ os_workspace.SRPCWorkspaceAuthoringServiceServer = (*AuthoringController)(nil)
