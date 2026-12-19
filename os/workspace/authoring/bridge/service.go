package os_workspace_authoring_bridge

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	os_workspace_authoring "github.com/s4wave/spacewave/os/workspace/authoring"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// pinnedSessionKey scopes cached pinned workspace metadata to one authenticated
// caller peer and workspace object key. Empty callerPeerID preserves local behavior.
type pinnedSessionKey struct {
	// callerPeerID is the authenticated remote caller peer, or empty locally.
	callerPeerID string
	// wsKey is the trimmed Space World workspace object key.
	wsKey string
}

// pinnedKeyFromContext builds the caller-scoped pinned metadata map key.
func pinnedKeyFromContext(ctx context.Context, wsKey string) pinnedSessionKey {
	return pinnedSessionKey{
		callerPeerID: strings.TrimSpace(objecttype.CallerFromContext(ctx).PeerID),
		wsKey:        strings.TrimSpace(wsKey),
	}
}

// Authorizer enforces Space-scoped caller binding and read/write authority on
// every WorkspaceAuthoringService RPC.
type Authorizer interface {
	// CheckCaller verifies the caller is authorized to access this Space
	// (host-set caller or plugin explicitly bound to this Space).
	CheckCaller(ctx context.Context) error
	// CheckWriter verifies the caller holds write authority in this Space.
	CheckWriter(ctx context.Context) error
	// WriterPeerID returns the session peer ID used to sign SaveWorkspaceOp
	// commits, or empty when this mount is read-only.
	WriterPeerID() peer.ID
}

// pinnedWorkspaceMeta records the verified Space World source pins associated
// with an active authoring session so host staging paths never leak into
// saved workspaces or RPC responses.
type pinnedWorkspaceMeta struct {
	// SourceKey is the verified Space World object key for the primary source.
	SourceKey string
	// SourceRevision is the verified commit SHA or UnixFS root ref pin.
	SourceRevision string
	// BuildrootSourceKey optionally holds the standalone Buildroot World key.
	BuildrootSourceKey string
	// BuildrootRevision holds the verified Buildroot revision pin.
	BuildrootRevision string
	// LinuxRevision holds the verified Linux kernel revision pin.
	LinuxRevision string
	// ExtraRefs records verified extra config Space World object keys and pins.
	ExtraRefs []SourceRef
	// LayerSources maps extra layer names to their verified extra Space World source ref.
	LayerSources map[string]SourceRef
	// SavedCommittedRevision records the World draft_revision observed when this
	// session imported, hydrated, or last saved so remote World pin updates are detected.
	SavedCommittedRevision uint64
	// ImportedWorkspace retains the sanitized initial draft workspace from ImportProject.
	ImportedWorkspace *os_workspace.SkiffOSWorkspace
	// DraftRevision tracks the highest accepted ResolveDraft revision for the
	// current SavedCommittedRevision so out-of-order completions cannot regress pins.
	DraftRevision uint64
	// DraftDownloadsKey holds the last validated offline downloads World object key.
	DraftDownloadsKey string
	// DraftDownloadsRevision holds the last validated canonical UnixFS root pin for DraftDownloadsKey.
	DraftDownloadsRevision string
}

// Service implements os_workspace.SRPCWorkspaceAuthoringServiceServer over an
// authorized Space-scoped transport using verified pinned World Repo/UnixFS
// sources and a Forge-sandboxed Kconfig engine.
type Service struct {
	// le logs bridge lifecycle and authorization events.
	le *logrus.Entry
	// ws reads verified pinned sources and commits SaveWorkspaceOp in this Space.
	ws world.WorldState
	// auth enforces Space caller binding and writer authority.
	auth Authorizer
	// resolver checks out verified pinned Git Repo and UnixFS objects from ws.
	resolver *WorldSourceResolver
	// engine is the Forge-sandboxed os_kconfig.Engine passed to inner controllers.
	engine os_kconfig.Engine
	// scratchRoot holds server-owned isolated scratch directories.
	scratchRoot string
	// linuxSourceRef optionally pins a Space World Linux source tree.
	linuxSourceRef string
	// linuxTarballRef optionally pins a Space World Linux tarball cache.
	linuxTarballRef string
	// now returns timestamps for SaveWorkspaceOp commits.
	now func() time.Time

	// initMu guards lazy initialization of inner and pinnedMeta.
	initMu sync.Mutex
	// inner delegates layer planning, fencing, conflict detection, and saves.
	inner *os_workspace_authoring.AuthoringController
	// pinned maps caller-scoped workspace keys to their verified Space World source pins.
	pinned map[pinnedSessionKey]*pinnedWorkspaceMeta
}

// NewService constructs a Space-scoped WorkspaceAuthoringService bridge.
func NewService(opts Options) *Service {
	// Default server-owned staging and scratch directories strictly isolated per Space.
	le := opts.Logger
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}
	spaceScope := strings.TrimSpace(opts.SpaceID)
	stagingRoot := strings.TrimSpace(opts.StagingRoot)
	if stagingRoot == "" {
		if spaceScope != "" {
			stagingRoot = filepath.Join(os.TempDir(), "s4wave-os-authoring-stage", sanitizeSpaceSegment(spaceScope))
		} else if dir, err := os.MkdirTemp("", "s4wave-os-authoring-stage-*"); err == nil {
			stagingRoot = dir
		}
	}
	scratchRoot := strings.TrimSpace(opts.ScratchRoot)
	if scratchRoot == "" {
		if spaceScope != "" {
			scratchRoot = filepath.Join(os.TempDir(), "s4wave-os-authoring-scratch", sanitizeSpaceSegment(spaceScope))
		} else if dir, err := os.MkdirTemp("", "s4wave-os-authoring-scratch-*"); err == nil {
			scratchRoot = dir
		}
	}
	return &Service{
		le:              le,
		ws:              opts.WorldState,
		auth:            opts.Authorizer,
		resolver:        NewWorldSourceResolver(le, opts.WorldState, stagingRoot),
		engine:          opts.Engine,
		scratchRoot:     scratchRoot,
		linuxSourceRef:  strings.TrimSpace(opts.LinuxSourceRef),
		linuxTarballRef: strings.TrimSpace(opts.LinuxTarballRef),
		now:             opts.Now,
		pinned:          make(map[pinnedSessionKey]*pinnedWorkspaceMeta),
	}
}

// ImportProject verifies and stages pinned Space World Repo/UnixFS sources
// strictly read-only, rejecting any host filesystem path or unpinned reference.
func (s *Service) ImportProject(
	ctx context.Context,
	req *os_workspace.ImportProjectRequest,
) (*os_workspace.ImportProjectResponse, error) {
	// Authorize the Space caller and validate required request fields.
	if err := s.checkCaller(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return nil, errors.New("authoring bridge: workspace_key is required")
	}
	wsKey, err := ValidateWorldObjectKey(req.GetWorkspaceKey())
	if err != nil {
		return nil, errors.Wrap(err, "invalid workspace_key")
	}

	// Read any existing saved workspace to check fallback pins and write authority.
	saved, exists, err := os_workspace.ReadWorkspace(ctx, s.ws, wsKey)
	if err != nil {
		return nil, errors.Wrap(err, "read saved workspace")
	}
	fallbackPin := ""
	if exists && saved != nil {
		rawKey := strings.TrimSpace(req.GetSourceRoot())
		if idx := strings.LastIndex(rawKey, "@"); idx >= 0 {
			rawKey = rawKey[:idx]
		}
		if rawKey == saved.GetSkiffosSourceKey() {
			fallbackPin = saved.GetSkiffosRevision()
		} else if rawKey == saved.GetBuildrootSourceKey() {
			fallbackPin = saved.GetBuildrootRevision()
		}
	}

	// Parse and verify the primary source reference and every extra config root.
	primaryRef, err := ParseSourceRef(req.GetSourceRoot(), fallbackPin)
	if err != nil {
		return nil, err
	}
	extraRefs := make([]SourceRef, 0, len(req.GetExtraConfigRoots()))
	for _, rawExtra := range req.GetExtraConfigRoots() {
		ref, perr := ParseSourceRef(rawExtra, "")
		if perr != nil {
			return nil, errors.Wrapf(perr, "extra config root %q", rawExtra)
		}
		extraRefs = append(extraRefs, ref)
	}

	// Require writer authority when creating a new import or changing saved sources.
	if !isReadOnlyRehydrate(exists, saved, primaryRef, req.GetSkiffConfig(), extraRefs) {
		if err := s.checkWriter(ctx); err != nil {
			return nil, err
		}
	}

	// Stage the verified Space World sources read-only and delegate to AuthoringController.
	resp, meta, err := s.stageAndImport(ctx, wsKey, primaryRef, extraRefs, req, saved)
	if err != nil {
		return nil, err
	}
	if exists && saved != nil {
		meta.SavedCommittedRevision = saved.GetDraftRevision()
	}
	s.setPinnedMetaFor(ctx, wsKey, meta)
	sanitizeState(resp.GetState(), meta)
	sanitizeLayers(resp.GetAvailableLayers(), meta)
	return resp, nil
}

// PreviewLayers computes SkiffOS layer dependency expansion and merge order
// for an authorized Space caller without mutating committed state.
func (s *Service) PreviewLayers(
	ctx context.Context,
	req *os_workspace.PreviewLayersRequest,
) (*os_workspace.PreviewLayersResponse, error) {
	// Authorize the Space caller and reject host paths in proposed layer sources.
	if err := s.checkCaller(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return nil, errors.New("authoring bridge: workspace_key is required")
	}
	wsKey, err := ValidateWorldObjectKey(req.GetWorkspaceKey())
	if err != nil {
		return nil, errors.Wrap(err, "invalid workspace_key")
	}
	for _, layer := range req.GetLayers() {
		if key := strings.TrimSpace(layer.GetSourceObjectKey()); key != "" {
			if _, kerr := ValidateWorldObjectKey(key); kerr != nil {
				return nil, errors.Wrapf(kerr, "layer %q source_object_key", layer.GetName())
			}
		}
	}

	// Hydrate from saved World state when needed and delegate to AuthoringController.
	inner, meta, err := s.ensureHydrated(ctx, wsKey)
	if err != nil {
		return nil, err
	}
	resp, err := inner.PreviewLayers(ctx, req)
	if err != nil {
		return nil, err
	}
	sanitizeLayerPlan(resp.GetLayerPlan(), meta)
	return resp, nil
}

// GetCatalog returns the pinned Buildroot or Linux Kconfig catalog evaluated
// inside Forge Sandbox isolation. Responses exceeding StarPC's unary packet
// limit fail explicitly with ErrCatalogTooLarge instead of dropping fields;
// callers should use StreamCatalog for lossless full-catalog transport.
func (s *Service) GetCatalog(
	ctx context.Context,
	req *os_workspace.GetCatalogRequest,
) (*os_workspace.GetCatalogResponse, error) {
	// Authorize the Space caller and validate the requested workspace key.
	if err := s.checkCaller(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return nil, errors.New("authoring bridge: workspace_key is required")
	}
	wsKey, err := ValidateWorldObjectKey(req.GetWorkspaceKey())
	if err != nil {
		return nil, errors.Wrap(err, "invalid workspace_key")
	}

	// Hydrate the saved workspace, fetch the catalog, and refuse lossy truncation.
	inner, _, err := s.ensureHydrated(ctx, wsKey)
	if err != nil {
		return nil, err
	}
	resp, err := inner.GetCatalog(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.SizeVT() > os_workspace.MaxUnaryCatalogBytes {
		return nil, errors.Wrapf(
			ErrCatalogTooLarge,
			"catalog size %d exceeds StarPC unary limit %d",
			resp.SizeVT(),
			os_workspace.MaxUnaryCatalogBytes,
		)
	}
	return resp, nil
}

// StreamCatalog authorizes the Space caller, hydrates a saved workspace when
// needed, and streams the complete DomainCatalog losslessly as ordered, bounded
// protobuf chunks with SHA-256 verification.
func (s *Service) StreamCatalog(
	req *os_workspace.GetCatalogRequest,
	strm os_workspace.SRPCWorkspaceAuthoringService_StreamCatalogStream,
) error {
	// Authorize the Space caller and validate the requested workspace key.
	ctx := strm.Context()
	if err := s.checkCaller(ctx); err != nil {
		return err
	}
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return errors.New("authoring bridge: workspace_key is required")
	}
	wsKey, err := ValidateWorldObjectKey(req.GetWorkspaceKey())
	if err != nil {
		return errors.Wrap(err, "invalid workspace_key")
	}

	// Hydrate the saved workspace, load the complete catalog, and stream bounded chunks.
	inner, _, err := s.ensureHydrated(ctx, wsKey)
	if err != nil {
		return err
	}
	resp, err := inner.GetCatalog(ctx, req)
	if err != nil {
		return err
	}
	return os_workspace.SendCatalogChunks(resp.GetCatalog(), os_workspace.DefaultCatalogChunkBytes, strm.Send)
}

// ResolveDraft enforces Space authorization, source-pin integrity, and stale
// revision fencing before invoking the Forge-sandboxed Kconfig solver.
func (s *Service) ResolveDraft(
	ctx context.Context,
	req *os_workspace.ResolveDraftRequest,
) (*os_workspace.ResolveDraftResponse, error) {
	// Authorize the Space caller and validate workspace key and source fields.
	if err := s.checkCaller(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return nil, errors.New("authoring bridge: workspace_key is required")
	}
	wsKey, err := ValidateWorldObjectKey(req.GetWorkspaceKey())
	if err != nil {
		return nil, errors.Wrap(err, "invalid workspace_key")
	}
	if err := validateWorkspaceSourceKeys(req.GetWorkspace()); err != nil {
		return nil, err
	}

	// Hydrate the verified pinned session before evaluating edits.
	inner, meta, err := s.ensureHydrated(ctx, wsKey)
	if err != nil {
		return nil, err
	}

	// Require writer authority whenever the draft modifies edits or workspace state.
	if len(req.GetEdits()) > 0 || s.draftMutatesSaved(ctx, wsKey, req.GetWorkspace()) {
		if err := s.checkWriter(ctx); err != nil {
			return nil, err
		}
	}

	// Refuse requests that attempt to swap source keys or pins to unverified values.
	if err := checkSourcePinUnchanged(req.GetWorkspace(), meta); err != nil {
		return nil, err
	}

	// Stamp verified Space World source keys/pins onto the forwarded draft copy.
	forwarded := req.CloneVT()
	if forwarded.GetWorkspace().SizeVT() == 0 && meta != nil && meta.ImportedWorkspace != nil {
		forwarded.Workspace = meta.ImportedWorkspace.CloneVT()
	}
	if forwarded.GetWorkspace().SizeVT() != 0 {
		applyPinnedMeta(forwarded.Workspace, meta)
	}
	dlKey, dlRev, err := s.validateAndNormalizeDownloadsPin(ctx, forwarded.GetWorkspace())
	if err != nil {
		return nil, err
	}

	// Delegate to AuthoringController, cache accepted draft pins, and sanitize output.
	resp, err := inner.ResolveDraft(ctx, forwarded)
	if err != nil {
		return nil, err
	}
	if resp.GetSolveState().GetResolved() != nil && resp.GetSolveState().GetDraftRevision() == req.GetDraftRevision() {
		s.updatePinnedDraftWorkspaceFor(
			ctx,
			wsKey,
			req.GetBaseCommittedRevision(),
			req.GetDraftRevision(),
			forwarded.GetWorkspace(),
			dlKey,
			dlRev,
		)
	}
	sanitizeSolveState(resp.GetSolveState(), meta)
	return resp, nil
}

// SaveDraft enforces Space writer authority and commits verified minimal
// override fragments via SaveWorkspaceOp with optimistic revision fencing.
func (s *Service) SaveDraft(
	ctx context.Context,
	req *os_workspace.SaveDraftRequest,
) (*os_workspace.SaveDraftResponse, error) {
	// Require both Space caller binding and Space writer authority for every save.
	if err := s.checkCaller(ctx); err != nil {
		return nil, err
	}
	if err := s.checkWriter(ctx); err != nil {
		return nil, err
	}
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return nil, errors.New("authoring bridge: workspace_key is required")
	}
	wsKey, err := ValidateWorldObjectKey(req.GetWorkspaceKey())
	if err != nil {
		return nil, errors.Wrap(err, "invalid workspace_key")
	}

	// Re-verify any active offline downloads pin before committing to prevent TOCTOU drift.
	if meta := s.getPinnedMetaFor(ctx, wsKey); meta != nil {
		dlKey := strings.TrimSpace(meta.DraftDownloadsKey)
		dlRev := strings.TrimSpace(meta.DraftDownloadsRevision)
		if dlKey != "" || dlRev != "" {
			if dlKey == "" {
				return nil, errors.Wrap(ErrUnpinnedSource, "workspace downloads_revision requires downloads_source_key")
			}
			if _, _, verr := s.verifyDownloadsObject(ctx, dlKey, dlRev); verr != nil {
				return nil, verr
			}
		}
	}

	// Delegate to AuthoringController and sanitize the returned authoring state.
	inner, err := s.getOrInitInner(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := inner.SaveDraft(ctx, req)
	if err != nil {
		return nil, err
	}
	meta := s.getPinnedMetaFor(ctx, wsKey)
	if resp.GetSaved() {
		if updated := s.updatePinnedAfterSaveFor(ctx, wsKey, resp.GetState().GetCommittedRevision(), resp.GetState().GetWorkspace()); updated != nil {
			meta = updated
		}
	}
	sanitizeState(resp.GetState(), meta)
	return resp, nil
}

// WatchAuthoringState authorizes the Space caller, hydrates an existing saved
// workspace when available, and streams sanitized WorkspaceAuthoringState
// snapshots without polling.
func (s *Service) WatchAuthoringState(
	req *os_workspace.WatchAuthoringStateRequest,
	strm os_workspace.SRPCWorkspaceAuthoringService_WatchAuthoringStateStream,
) error {
	// Authorize the Space caller and validate the requested workspace key.
	ctx := strm.Context()
	if err := s.checkCaller(ctx); err != nil {
		return err
	}
	if req == nil || strings.TrimSpace(req.GetWorkspaceKey()) == "" {
		return errors.New("authoring bridge: workspace_key is required")
	}
	wsKey, err := ValidateWorldObjectKey(req.GetWorkspaceKey())
	if err != nil {
		return errors.Wrap(err, "invalid workspace_key")
	}

	// Best-effort hydrate a saved workspace so Watch emits immediately on open.
	inner, _, herr := s.ensureHydrated(ctx, wsKey)
	if herr != nil {
		if inner == nil {
			inner, err = s.getOrInitInner(ctx)
			if err != nil {
				return err
			}
		}
	}
	wrapped := &sanitizingWatchStream{
		SRPCWorkspaceAuthoringService_WatchAuthoringStateStream: strm,
		svc:   s,
		wsKey: wsKey,
	}
	return inner.WatchAuthoringState(req, wrapped)
}

// sanitizingWatchStream ensures every streamed WorkspaceAuthoringState carries
// verified Space World source keys and never exposes server staging paths.
type sanitizingWatchStream struct {
	os_workspace.SRPCWorkspaceAuthoringService_WatchAuthoringStateStream
	svc   *Service
	wsKey string
}

// Send sanitizes msg before forwarding it on the underlying StarPC stream.
func (w *sanitizingWatchStream) Send(msg *os_workspace.WorkspaceAuthoringState) error {
	clone := msg.CloneVT()
	sanitizeState(clone, w.svc.getPinnedMetaFor(w.Context(), w.wsKey))
	return w.SRPCWorkspaceAuthoringService_WatchAuthoringStateStream.Send(clone)
}

// checkCaller verifies the Space-scoped caller authorizer is present and admits ctx.
func (s *Service) checkCaller(ctx context.Context) error {
	if s == nil || s.auth == nil {
		return ErrAccessDenied
	}
	if err := s.auth.CheckCaller(ctx); err != nil {
		return errors.Wrap(ErrAccessDenied, err.Error())
	}
	return nil
}

// checkWriter verifies the caller holds write authority in this Space.
func (s *Service) checkWriter(ctx context.Context) error {
	if s == nil || s.auth == nil {
		return ErrWriteDenied
	}
	if err := s.auth.CheckWriter(ctx); err != nil {
		return errors.Wrap(ErrWriteDenied, err.Error())
	}
	if s.auth.WriterPeerID() == "" {
		return ErrWriteDenied
	}
	return nil
}

// getOrInitInner lazily resolves optional pinned Linux sources from the Space
// World and constructs the wrapped AuthoringController.
func (s *Service) getOrInitInner(ctx context.Context) (*os_workspace_authoring.AuthoringController, error) {
	// Return the existing controller immediately once initialized.
	s.initMu.Lock()
	defer s.initMu.Unlock()
	if s.inner != nil {
		return s.inner, nil
	}
	if s.ws == nil {
		return nil, errors.New("authoring bridge: Space World state is required")
	}

	// Stage optional pinned Linux source and tarball objects from this Space World.
	linuxSrcDir := ""
	if s.linuxSourceRef != "" {
		ref, err := ParseSourceRef(s.linuxSourceRef, "")
		if err != nil {
			return nil, errors.Wrap(err, "parse pinned linux source ref")
		}
		resolved, err := s.resolver.ResolveAndStage(ctx, ref)
		if err != nil {
			return nil, errors.Wrap(err, "stage pinned linux source")
		}
		linuxSrcDir = resolved.StageDir
	}
	linuxTarDir := ""
	if s.linuxTarballRef != "" {
		ref, err := ParseSourceRef(s.linuxTarballRef, "")
		if err != nil {
			return nil, errors.Wrap(err, "parse pinned linux tarball ref")
		}
		resolved, err := s.resolver.ResolveAndStage(ctx, ref)
		if err != nil {
			return nil, errors.Wrap(err, "stage pinned linux tarballs")
		}
		linuxTarDir = resolved.StageDir
	}

	// Construct AuthoringController backed by this Space's World and sandbox engine.
	var sender peer.ID
	if s.auth != nil {
		sender = s.auth.WriterPeerID()
	}
	s.inner = os_workspace_authoring.NewAuthoringController(
		s.le,
		s.engine,
		os_workspace_authoring.ControllerOptions{
			WorldState:      s.ws,
			Sender:          sender,
			ScratchRoot:     s.scratchRoot,
			LinuxSourceDir:  linuxSrcDir,
			LinuxTarballDir: linuxTarDir,
			Now:             s.now,
		},
	)
	return s.inner, nil
}

// ensureHydrated returns the inner controller and verified metadata for wsKey,
// automatically importing an existing saved workspace from the Space World on
// first access and re-hydrating whenever another session or peer commits new
// source keys, pins, or extra layer config roots.
func (s *Service) ensureHydrated(
	ctx context.Context,
	wsKey string,
) (*os_workspace_authoring.AuthoringController, *pinnedWorkspaceMeta, error) {
	// Initialize the inner controller and inspect the current saved workspace head.
	inner, err := s.getOrInitInner(ctx)
	if err != nil {
		return nil, nil, err
	}
	saved, exists, err := os_workspace.ReadWorkspace(ctx, s.ws, wsKey)
	if err != nil {
		return inner, nil, errors.Wrap(err, "read saved workspace for hydration")
	}

	// Revalidate any cached session against remote World source pin changes (P1-5).
	if meta := s.getPinnedMetaFor(ctx, wsKey); meta != nil {
		if !exists || saved == nil {
			return inner, meta, nil
		}
		if saved.GetDraftRevision() == meta.SavedCommittedRevision {
			inner.SyncCommittedWorkspaceFor(ctx, wsKey, saved)
			return inner, meta, nil
		}
		savedPrimary, savedExtras, serr := extractSavedSourcePins(saved)
		if serr != nil {
			return inner, nil, serr
		}
		if pinnedMetaMatchesSources(meta, savedPrimary, savedExtras, saved) {
			inner.SyncCommittedWorkspaceFor(ctx, wsKey, saved)
			if updated := s.updatePinnedAfterSaveFor(ctx, wsKey, saved.GetDraftRevision(), saved); updated != nil {
				meta = updated
			}
			return inner, meta, nil
		}
		return s.rehydrateFromSaved(ctx, inner, wsKey, saved, savedPrimary, savedExtras)
	}

	// Require an existing saved workspace when no active session exists.
	if !exists || saved == nil {
		return inner, nil, os_workspace.ErrWorkspaceNotFound
	}
	primaryRef, extraRefs, err := extractSavedSourcePins(saved)
	if err != nil {
		return inner, nil, err
	}
	return s.rehydrateFromSaved(ctx, inner, wsKey, saved, primaryRef, extraRefs)
}

// rehydrateFromSaved stages primaryRef and all saved extraRefs and updates the
// inner controller and verified metadata cache for wsKey.
func (s *Service) rehydrateFromSaved(
	ctx context.Context,
	inner *os_workspace_authoring.AuthoringController,
	wsKey string,
	saved *os_workspace.SkiffOSWorkspace,
	primaryRef SourceRef,
	extraRefs []SourceRef,
) (*os_workspace_authoring.AuthoringController, *pinnedWorkspaceMeta, error) {
	// Rebuild the ImportProject request with saved layers and extra config roots.
	layerNames := make([]string, 0, len(saved.GetLayers()))
	for _, layer := range saved.GetLayers() {
		if name := strings.TrimSpace(layer.GetName()); name != "" {
			layerNames = append(layerNames, name)
		}
	}
	impReq := &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SkiffConfig:        layerNames,
		SkiffWorkspaceName: saved.GetSkiffWorkspaceName(),
		SourceMode:         saved.GetSourceMode(),
	}
	_, meta, err := s.stageAndImport(ctx, wsKey, primaryRef, extraRefs, impReq, saved)
	if err != nil {
		return inner, nil, err
	}
	meta.SavedCommittedRevision = saved.GetDraftRevision()
	s.setPinnedMetaFor(ctx, wsKey, meta)
	return inner, meta, nil
}

// stageAndImport resolves primaryRef and extraRefs strictly from this Space's
// World, invokes inner.ImportProject with server-owned staged dirs, and returns
// the response and verified source metadata.
func (s *Service) stageAndImport(
	ctx context.Context,
	wsKey string,
	primaryRef SourceRef,
	extraRefs []SourceRef,
	req *os_workspace.ImportProjectRequest,
	saved *os_workspace.SkiffOSWorkspace,
) (*os_workspace.ImportProjectResponse, *pinnedWorkspaceMeta, error) {
	// Resolve and verify the primary source and every extra config root in this Space.
	primary, err := s.resolver.ResolveAndStage(ctx, primaryRef)
	if err != nil {
		return nil, nil, err
	}
	stagedExtras := make([]string, 0, len(extraRefs))
	resolvedExtras := make([]SourceRef, 0, len(extraRefs))
	for _, ref := range extraRefs {
		res, serr := s.resolver.ResolveAndStage(ctx, ref)
		if serr != nil {
			return nil, nil, serr
		}
		stagedExtras = append(stagedExtras, res.StageDir)
		resolvedExtras = append(resolvedExtras, SourceRef{ObjectKey: res.ObjectKey, Pin: res.Pin})
	}

	// Import into AuthoringController using only server-staged read-only paths.
	inner, err := s.getOrInitInner(ctx)
	if err != nil {
		return nil, nil, err
	}
	forwarded := &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         primary.StageDir,
		SkiffConfig:        slices.Clone(req.GetSkiffConfig()),
		SkiffWorkspaceName: req.GetSkiffWorkspaceName(),
		ExtraConfigRoots:   stagedExtras,
		SourceMode:         req.GetSourceMode(),
	}
	resp, err := inner.ImportProject(ctx, forwarded)
	if err != nil {
		return nil, nil, err
	}

	// Record the verified Space World keys, pins, and extra layer source mapping.
	layerSources := mapExtraLayerSources(stagedExtras, resolvedExtras, resp.GetAvailableLayers())
	meta := &pinnedWorkspaceMeta{
		SourceKey:          primary.ObjectKey,
		SourceRevision:     primary.Pin,
		BuildrootSourceKey: saved.GetBuildrootSourceKey(),
		BuildrootRevision:  saved.GetBuildrootRevision(),
		LinuxRevision:      saved.GetLinuxRevision(),
		ExtraRefs:          resolvedExtras,
		LayerSources:       layerSources,
	}
	if resp.GetState().GetWorkspace().SizeVT() > 0 {
		if meta.BuildrootRevision == "" {
			meta.BuildrootRevision = resp.GetState().GetWorkspace().GetBuildrootRevision()
		}
		if meta.LinuxRevision == "" {
			meta.LinuxRevision = resp.GetState().GetWorkspace().GetLinuxRevision()
		}
		wsCopy := resp.GetState().GetWorkspace().CloneVT()
		applyPinnedMeta(wsCopy, meta)
		meta.ImportedWorkspace = wsCopy
		meta.DraftDownloadsKey = strings.TrimSpace(wsCopy.GetDownloadsSourceKey())
		meta.DraftDownloadsRevision = strings.TrimSpace(wsCopy.GetDownloadsRevision())
	}
	return resp, meta, nil
}

// setPinnedMeta stores the verified Space World source metadata for local wsKey.
func (s *Service) setPinnedMeta(wsKey string, meta *pinnedWorkspaceMeta) {
	s.setPinnedMetaFor(context.Background(), wsKey, meta)
}

// setPinnedMetaFor stores the verified Space World source metadata scoped to ctx and wsKey.
func (s *Service) setPinnedMetaFor(ctx context.Context, wsKey string, meta *pinnedWorkspaceMeta) {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	s.pinned[pinnedKeyFromContext(ctx, wsKey)] = meta
}

// getPinnedMeta retrieves the verified Space World source metadata for local wsKey.
func (s *Service) getPinnedMeta(wsKey string) *pinnedWorkspaceMeta {
	return s.getPinnedMetaFor(context.Background(), wsKey)
}

// getPinnedMetaFor retrieves the verified Space World source metadata scoped to ctx and wsKey.
func (s *Service) getPinnedMetaFor(ctx context.Context, wsKey string) *pinnedWorkspaceMeta {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	return s.pinned[pinnedKeyFromContext(ctx, wsKey)]
}

// updatePinnedAfterSaveFor replaces the caller-scoped cached immutable metadata
// entry with a shallow copy carrying rev and the sanitized saved workspace so
// subsequent edits-only ResolveDraft calls preserve saved downloads pins.
func (s *Service) updatePinnedAfterSaveFor(
	ctx context.Context,
	wsKey string,
	rev uint64,
	savedWS *os_workspace.SkiffOSWorkspace,
) *pinnedWorkspaceMeta {
	// Look up the current immutable metadata entry under initMu.
	key := pinnedKeyFromContext(ctx, wsKey)
	s.initMu.Lock()
	defer s.initMu.Unlock()
	cur := s.pinned[key]
	if cur == nil {
		return nil
	}

	// Publish a shallow copy with the updated committed revision and workspace.
	next := *cur
	next.SavedCommittedRevision = rev
	next.DraftRevision = 0
	if savedWS != nil && savedWS.SizeVT() != 0 {
		wsCopy := savedWS.CloneVT()
		applyPinnedMeta(wsCopy, &next)
		next.ImportedWorkspace = wsCopy
		next.DraftDownloadsKey = strings.TrimSpace(wsCopy.GetDownloadsSourceKey())
		next.DraftDownloadsRevision = strings.TrimSpace(wsCopy.GetDownloadsRevision())
	}
	s.pinned[key] = &next
	return &next
}

// updatePinnedDraftWorkspaceFor updates the caller-scoped cached workspace
// snapshot and verified offline downloads pin after ResolveDraft resolves a
// draft mutation, ignoring stale or out-of-order completions.
func (s *Service) updatePinnedDraftWorkspaceFor(
	ctx context.Context,
	wsKey string,
	baseCommittedRev uint64,
	draftRev uint64,
	draftWS *os_workspace.SkiffOSWorkspace,
	dlKey string,
	dlRev string,
) {
	// Look up the current cached metadata entry under initMu and enforce monotonic order.
	if draftWS == nil || draftWS.SizeVT() == 0 {
		return
	}
	key := pinnedKeyFromContext(ctx, wsKey)
	s.initMu.Lock()
	defer s.initMu.Unlock()
	cur := s.pinned[key]
	if cur == nil {
		return
	}
	if cur.SavedCommittedRevision > baseCommittedRev || draftRev < cur.DraftRevision {
		return
	}

	// Publish a shallow copy carrying the accepted draft workspace and downloads pin.
	next := *cur
	next.DraftRevision = draftRev
	next.ImportedWorkspace = draftWS.CloneVT()
	next.DraftDownloadsKey = dlKey
	next.DraftDownloadsRevision = dlRev
	s.pinned[key] = &next
}

// validateAndNormalizeDownloadsPin enforces the offline downloads pin contract
// matching os/build/service verifyDownloadsObject. Both fields empty is valid,
// either field alone fails closed with ErrUnpinnedSource, and a populated pair
// must name a Space World UnixFS object whose immutable root BlockRef matches
// downloads_revision.
func (s *Service) validateAndNormalizeDownloadsPin(
	ctx context.Context,
	ws *os_workspace.SkiffOSWorkspace,
) (string, string, error) {
	// Allow omitted workspaces or explicitly cleared downloads fields.
	if ws == nil || ws.SizeVT() == 0 {
		return "", "", nil
	}
	dlKeyRaw := strings.TrimSpace(ws.GetDownloadsSourceKey())
	dlRevRaw := strings.TrimSpace(ws.GetDownloadsRevision())
	if dlKeyRaw == "" && dlRevRaw == "" {
		ws.DownloadsSourceKey = ""
		ws.DownloadsRevision = ""
		return "", "", nil
	}
	if dlKeyRaw == "" {
		return "", "", errors.Wrap(ErrUnpinnedSource, "workspace downloads_revision requires downloads_source_key")
	}

	// Verify the UnixFS downloads object and normalize ws to its canonical key/pin.
	dlKey, dlRev, err := s.verifyDownloadsObject(ctx, dlKeyRaw, dlRevRaw)
	if err != nil {
		return "", "", err
	}
	ws.DownloadsSourceKey = dlKey
	ws.DownloadsRevision = dlRev
	return dlKey, dlRev, nil
}

// verifyDownloadsObject verifies that rawKey in this Space World is a UnixFS
// object whose immutable root BlockRef matches rawPin, matching the planner's
// os/build/service verifyDownloadsObject contract.
func (s *Service) verifyDownloadsObject(
	ctx context.Context,
	rawKey string,
	rawPin string,
) (string, string, error) {
	// Validate the Space World object key and require a well-formed UnixFS revision pin.
	if s == nil || s.ws == nil {
		return "", "", errors.New("authoring bridge: Space World state is required")
	}
	dlKey, err := ValidateWorldObjectKey(rawKey)
	if err != nil {
		return "", "", errors.Wrap(err, "downloads_source_key")
	}
	pin, err := validateBlockRefPin(rawPin)
	if err != nil {
		return "", "", errors.Wrapf(err, "downloads source %q", dlKey)
	}

	// Look up the downloads object and enforce UnixFS object type.
	obj, exists, err := s.ws.GetObject(ctx, dlKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return "", "", errors.Wrapf(err, "lookup downloads source %q", dlKey)
	}
	if !exists || obj == nil {
		return "", "", errors.Wrapf(ErrSourcePinMismatch, "downloads source %q not found in Space World", dlKey)
	}
	objType, typeErr := world_types.GetObjectType(ctx, s.ws, dlKey)
	if typeErr != nil {
		return "", "", errors.Wrapf(typeErr, "read downloads source type %q", dlKey)
	}
	if !isUnixFSObjectType(objType) {
		return "", "", errors.Wrapf(ErrSourcePinMismatch, "downloads source %q has non-unixfs type %q", dlKey, objType)
	}

	// Verify the immutable UnixFS root BlockRef matches pin.
	rootRef, _, rootErr := obj.GetRootRef(ctx)
	if rootErr != nil {
		return "", "", errors.Wrapf(rootErr, "read downloads source root ref %q", dlKey)
	}
	canonicalPin, matched := matchBlockRefPin(pin, rootRef.GetRootRef())
	if !matched {
		return "", "", errors.Wrapf(
			ErrSourcePinMismatch,
			"downloads source %q root %q does not match pin %q",
			dlKey,
			rootRef.GetRootRef().MarshalString(),
			pin,
		)
	}
	return dlKey, canonicalPin, nil
}

// draftMutatesSaved reports whether draftWS differs from the saved workspace
// stored in the Space World at wsKey.
func (s *Service) draftMutatesSaved(ctx context.Context, wsKey string, draftWS *os_workspace.SkiffOSWorkspace) bool {
	if draftWS == nil || draftWS.SizeVT() == 0 {
		return false
	}
	saved, exists, err := os_workspace.ReadWorkspace(ctx, s.ws, wsKey)
	if err != nil || !exists || saved == nil {
		return true
	}
	return !saved.EqualVT(draftWS)
}

// extractSavedSourcePins extracts the verified primary source reference and any
// distinct extra layer source references stored in a saved workspace.
func extractSavedSourcePins(saved *os_workspace.SkiffOSWorkspace) (SourceRef, []SourceRef, error) {
	// Parse the primary SkiffOS or standalone Buildroot source reference.
	rawKey := strings.TrimSpace(saved.GetSkiffosSourceKey())
	rawPin := strings.TrimSpace(saved.GetSkiffosRevision())
	if rawKey == "" && strings.TrimSpace(saved.GetBuildrootSourceKey()) != "" {
		rawKey = strings.TrimSpace(saved.GetBuildrootSourceKey())
		rawPin = strings.TrimSpace(saved.GetBuildrootRevision())
	}
	primaryRef, err := ParseSourceRef(rawKey, rawPin)
	if err != nil {
		return SourceRef{}, nil, err
	}

	// Collect deduplicated extra layer source references differing from primaryRef.
	var extras []SourceRef
	seen := map[SourceRef]bool{primaryRef: true}
	for _, layer := range saved.GetLayers() {
		if layer == nil {
			continue
		}
		lKey := strings.TrimSpace(layer.GetSourceObjectKey())
		if lKey == "" || lKey == primaryRef.ObjectKey {
			continue
		}
		ref, lerr := ParseSourceRef(lKey, strings.TrimSpace(layer.GetSourceRevision()))
		if lerr != nil {
			return SourceRef{}, nil, errors.Wrapf(lerr, "saved layer %q source", layer.GetName())
		}
		if !seen[ref] {
			seen[ref] = true
			extras = append(extras, ref)
		}
	}
	return primaryRef, extras, nil
}

// pinnedMetaMatchesSources reports whether meta has the exact same primary
// source, ordered extra config source references, and saved downloads pin.
func pinnedMetaMatchesSources(
	meta *pinnedWorkspaceMeta,
	primary SourceRef,
	extras []SourceRef,
	saved *os_workspace.SkiffOSWorkspace,
) bool {
	// Compare primary source key/pin and ordered extra source references verbatim.
	if meta == nil {
		return false
	}
	if meta.SourceKey != primary.ObjectKey || meta.SourceRevision != primary.Pin {
		return false
	}
	if meta.DraftDownloadsKey != strings.TrimSpace(saved.GetDownloadsSourceKey()) ||
		meta.DraftDownloadsRevision != strings.TrimSpace(saved.GetDownloadsRevision()) {
		return false
	}
	if len(meta.ExtraRefs) != len(extras) {
		return false
	}
	for i := range extras {
		if meta.ExtraRefs[i] != extras[i] {
			return false
		}
	}
	return true
}

// mapExtraLayerSources resolves which available layers come from staged extra
// config roots so saved workspaces retain each extra layer's real World key/pin.
func mapExtraLayerSources(
	stagedExtras []string,
	resolvedExtras []SourceRef,
	available []*os_workspace.ResolvedLayer,
) map[string]SourceRef {
	// Skip mapping when no extra config roots were staged.
	if len(stagedExtras) == 0 || len(stagedExtras) != len(resolvedExtras) {
		return nil
	}

	// Match each available layer directory against staged extra config roots in precedence order.
	out := make(map[string]SourceRef)
	for _, layer := range available {
		if layer == nil {
			continue
		}
		name := strings.TrimSpace(layer.GetName())
		if name == "" {
			continue
		}
		rel := filepath.FromSlash(name)
		for i, extraDir := range stagedExtras {
			if info, err := os.Stat(filepath.Join(extraDir, rel)); err == nil && info.IsDir() {
				out[name] = resolvedExtras[i]
				break
			}
			if info, err := os.Stat(filepath.Join(extraDir, "configs", rel)); err == nil && info.IsDir() {
				out[name] = resolvedExtras[i]
				break
			}
		}
	}
	return out
}

// isReadOnlyRehydrate reports whether an ImportProject request merely reopens
// an already-saved workspace at its exact saved source key, pin, extras, and layers.
func isReadOnlyRehydrate(
	exists bool,
	saved *os_workspace.SkiffOSWorkspace,
	primaryRef SourceRef,
	reqLayers []string,
	extraRefs []SourceRef,
) bool {
	// Require an existing saved workspace whose primary and extra source pins match.
	if !exists || saved == nil {
		return false
	}
	savedPrimary, savedExtras, err := extractSavedSourcePins(saved)
	if err != nil || savedPrimary != primaryRef || len(savedExtras) != len(extraRefs) {
		return false
	}
	for i := range extraRefs {
		if savedExtras[i] != extraRefs[i] {
			return false
		}
	}

	// Confirm the requested layers either omit overrides or match the saved layer order.
	if len(reqLayers) == 0 {
		return true
	}
	if len(reqLayers) != len(saved.GetLayers()) {
		return false
	}
	for i, name := range reqLayers {
		if strings.TrimSpace(name) != saved.GetLayers()[i].GetName() {
			return false
		}
	}
	return true
}

// validateWorkspaceSourceKeys rejects any host path supplied inside workspace
// source fields or layer source object keys.
func validateWorkspaceSourceKeys(ws *os_workspace.SkiffOSWorkspace) error {
	// Check top-level SkiffOS and Buildroot Space World object keys.
	if ws == nil || ws.SizeVT() == 0 {
		return nil
	}
	if key := strings.TrimSpace(ws.GetSkiffosSourceKey()); key != "" {
		if _, err := ValidateWorldObjectKey(key); err != nil {
			return errors.Wrap(err, "skiffos_source_key")
		}
	}
	if key := strings.TrimSpace(ws.GetBuildrootSourceKey()); key != "" {
		if _, err := ValidateWorldObjectKey(key); err != nil {
			return errors.Wrap(err, "buildroot_source_key")
		}
	}
	if key := strings.TrimSpace(ws.GetDownloadsSourceKey()); key != "" {
		if _, err := ValidateWorldObjectKey(key); err != nil {
			return errors.Wrap(err, "downloads_source_key")
		}
	}

	// Check every layer's optional source_object_key.
	for _, layer := range ws.GetLayers() {
		if key := strings.TrimSpace(layer.GetSourceObjectKey()); key != "" {
			if _, err := ValidateWorldObjectKey(key); err != nil {
				return errors.Wrapf(err, "layer %q source_object_key", layer.GetName())
			}
		}
	}
	return nil
}

// checkSourcePinUnchanged refuses ResolveDraft calls that attempt to redirect
// a session to a different unverified SkiffOS, Buildroot, or layer source key
// or revision without importing.
func checkSourcePinUnchanged(ws *os_workspace.SkiffOSWorkspace, meta *pinnedWorkspaceMeta) error {
	// Verify top-level SkiffOS and Buildroot source keys and revision pins.
	if ws == nil || ws.SizeVT() == 0 || meta == nil {
		return nil
	}
	if key := strings.TrimSpace(ws.GetSkiffosSourceKey()); key != "" && key != meta.SourceKey {
		return errors.Wrapf(ErrSourcePinMismatch, "draft skiffos_source_key %q != verified %q", key, meta.SourceKey)
	}
	if rev := strings.TrimSpace(ws.GetSkiffosRevision()); rev != "" && rev != meta.SourceRevision {
		return errors.Wrapf(ErrSourcePinMismatch, "draft skiffos_revision %q != verified %q", rev, meta.SourceRevision)
	}
	if key := strings.TrimSpace(ws.GetBuildrootSourceKey()); key != "" && key != meta.BuildrootSourceKey {
		return errors.Wrapf(ErrSourcePinMismatch, "draft buildroot_source_key %q != verified %q", key, meta.BuildrootSourceKey)
	}
	if rev := strings.TrimSpace(ws.GetBuildrootRevision()); rev != "" && rev != meta.BuildrootRevision {
		return errors.Wrapf(ErrSourcePinMismatch, "draft buildroot_revision %q != verified %q", rev, meta.BuildrootRevision)
	}

	// Verify every layer's source object key and revision pin against verified metadata.
	for _, layer := range ws.GetLayers() {
		if layer == nil {
			continue
		}
		expected := SourceRef{ObjectKey: meta.SourceKey, Pin: meta.SourceRevision}
		if extraRef, ok := meta.LayerSources[strings.TrimSpace(layer.GetName())]; ok {
			expected = extraRef
		}
		if key := strings.TrimSpace(layer.GetSourceObjectKey()); key != "" && key != expected.ObjectKey {
			return errors.Wrapf(ErrSourcePinMismatch, "draft layer %q source_object_key %q != verified %q", layer.GetName(), key, expected.ObjectKey)
		}
		if rev := strings.TrimSpace(layer.GetSourceRevision()); rev != "" && rev != expected.Pin {
			return errors.Wrapf(ErrSourcePinMismatch, "draft layer %q source_revision %q != verified %q", layer.GetName(), rev, expected.Pin)
		}
	}
	return nil
}

// applyPinnedMeta stamps verified Space World source keys and revisions onto ws.
func applyPinnedMeta(ws *os_workspace.SkiffOSWorkspace, meta *pinnedWorkspaceMeta) {
	// Stamp the primary SkiffOS, Buildroot, and Linux verified source pins.
	if ws == nil || meta == nil {
		return
	}
	ws.SkiffosSourceKey = meta.SourceKey
	ws.SkiffosRevision = meta.SourceRevision
	ws.BuildrootSourceKey = meta.BuildrootSourceKey
	ws.BuildrootRevision = meta.BuildrootRevision
	if meta.LinuxRevision != "" && ws.LinuxRevision == "" {
		ws.LinuxRevision = meta.LinuxRevision
	}

	// Stamp each layer's verified extra or primary source object key and revision.
	for _, layer := range ws.GetLayers() {
		if layer == nil {
			continue
		}
		if extraRef, ok := meta.LayerSources[strings.TrimSpace(layer.GetName())]; ok {
			layer.SourceObjectKey = extraRef.ObjectKey
			layer.SourceRevision = extraRef.Pin
			continue
		}
		layer.SourceObjectKey = meta.SourceKey
		layer.SourceRevision = meta.SourceRevision
	}
}

// sanitizeState stamps verified Space World pins onto state and strips any
// server staging paths from embedded layer plans.
func sanitizeState(state *os_workspace.WorkspaceAuthoringState, meta *pinnedWorkspaceMeta) {
	if state == nil || meta == nil {
		return
	}
	applyPinnedMeta(state.GetWorkspace(), meta)
	sanitizeLayerPlan(state.GetLayerPlan(), meta)
	sanitizeSolveState(state.GetSolveState(), meta)
}

// sanitizeSolveState sanitizes nested layer plans inside SolveState.
func sanitizeSolveState(solve *os_workspace.SolveState, meta *pinnedWorkspaceMeta) {
	if solve == nil || meta == nil {
		return
	}
	if resolved := solve.GetResolved(); resolved != nil {
		sanitizeLayerPlan(resolved.GetLayerPlan(), meta)
	}
	if stale := solve.GetStale(); stale != nil && stale.GetLastResolved().SizeVT() > 0 {
		sanitizeLayerPlan(stale.GetLastResolved().GetLayerPlan(), meta)
	}
}

// sanitizeLayerPlan ensures ResolvedLayer entries reference verified Space
// World object keys rather than host staging paths.
func sanitizeLayerPlan(plan *os_workspace.LayerPlan, meta *pinnedWorkspaceMeta) {
	if plan == nil || meta == nil {
		return
	}
	sanitizeLayers(plan.GetEffectiveLayers(), meta)
}

// sanitizeLayers stamps verified extra or primary Space World object keys and
// revision pins onto every ResolvedLayer so host or unverified paths never leak.
func sanitizeLayers(layers []*os_workspace.ResolvedLayer, meta *pinnedWorkspaceMeta) {
	if meta == nil {
		return
	}
	for _, layer := range layers {
		if layer == nil {
			continue
		}
		if extraRef, ok := meta.LayerSources[strings.TrimSpace(layer.GetName())]; ok {
			layer.SourceObjectKey = extraRef.ObjectKey
			layer.SourceRevision = extraRef.Pin
			continue
		}
		layer.SourceObjectKey = meta.SourceKey
		layer.SourceRevision = meta.SourceRevision
	}
}

// _ is a type assertion.
var _ os_workspace.SRPCWorkspaceAuthoringServiceServer = (*Service)(nil)
