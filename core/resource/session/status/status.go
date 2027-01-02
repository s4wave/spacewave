// Package status reports system diagnostics and session recovery state.
package status

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	spacewave_launcher "github.com/s4wave/spacewave/core/provider/spacewave/launcher"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/space"
	spacewave_transport "github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	s4wave_status "github.com/s4wave/spacewave/sdk/status"
)

// StatusResource implements the SystemStatusService for a session.
type StatusResource struct {
	b    bus.Bus
	sess session.Session
	// rendererRecoveryCtr stores renderer-published, session-local recovery
	// facts. The facts are diagnostic status only and are not persisted.
	rendererRecoveryCtr *ccontainer.CContainer[*s4wave_status.ReportRecoveryStatusRequest]
}

// NewStatusResource creates a new StatusResource.
func NewStatusResource(
	b bus.Bus,
	rendererRecoveryCtr *ccontainer.CContainer[*s4wave_status.ReportRecoveryStatusRequest],
) *StatusResource {
	return NewStatusResourceWithSession(b, nil, rendererRecoveryCtr)
}

// NewStatusResourceWithSession creates a new StatusResource for sess.
func NewStatusResourceWithSession(
	b bus.Bus,
	sess session.Session,
	rendererRecoveryCtr *ccontainer.CContainer[*s4wave_status.ReportRecoveryStatusRequest],
) *StatusResource {
	if rendererRecoveryCtr == nil {
		rendererRecoveryCtr = newRendererRecoveryCtr()
	}
	return &StatusResource{
		b:                   b,
		sess:                sess,
		rendererRecoveryCtr: rendererRecoveryCtr,
	}
}

// maxStoreDepth bounds the walk into a held store's parts.
const maxStoreDepth = 8

// WatchControllers streams the list of active controllers on change.
func (r *StatusResource) WatchControllers(
	_ *s4wave_status.WatchControllersRequest,
	strm s4wave_status.SRPCSystemStatusService_WatchControllersStream,
) error {
	// Send the list whenever the controllers or a held store change. The held
	// stores are read before the list, so a change in between wakes the watch.
	ctx := strm.Context()
	var prev *s4wave_status.WatchControllersResponse
	for {
		waitCh := r.controllersWaitCh()
		ctrls := r.b.GetControllers()
		held := heldStores(ctrls)
		resp := buildControllersResponse(ctrls)
		if prev == nil || !resp.EqualVT(prev) {
			if err := strm.Send(resp); err != nil {
				return err
			}
			prev = resp
		}

		// Wait for a controller change or a held store change.
		watchCtx, cancel := context.WithCancel(ctx)
		storeCh := watchHeldStores(watchCtx, held)
		select {
		case <-ctx.Done():
			cancel()
			return context.Canceled
		case <-waitCh:
		case <-storeCh:
		}
		cancel()
	}
}

// heldStore is a store holder and the store it held when read.
type heldStore struct {
	holder block.StoreHolder
	store  block.StoreOps
}

// heldStores reads the store each StoreHolder controller holds.
func heldStores(ctrls []controller.Controller) []heldStore {
	var held []heldStore
	for _, c := range ctrls {
		if holder, ok := c.(block.StoreHolder); ok {
			held = append(held, heldStore{holder: holder, store: holder.GetHeldStore()})
		}
	}
	return held
}

// watchHeldStores returns a channel closed when any holder's store differs
// from the store read in held. Its watches end with ctx.
func watchHeldStores(ctx context.Context, held []heldStore) <-chan struct{} {
	changed := make(chan struct{})
	var once sync.Once
	for _, h := range held {
		go func() {
			if _, err := h.holder.WaitHeldStore(ctx, h.store); err == nil {
				once.Do(func() { close(changed) })
			}
		}()
	}
	return changed
}

// buildControllersResponse describes each controller and the store it holds.
func buildControllersResponse(ctrls []controller.Controller) *s4wave_status.WatchControllersResponse {
	infos := make([]*s4wave_status.ControllerInfo, len(ctrls))
	for i, c := range ctrls {
		ci := c.GetControllerInfo()
		infos[i] = &s4wave_status.ControllerInfo{
			Id:          ci.GetId(),
			Version:     ci.GetVersion(),
			Description: ci.GetDescription(),
		}
		if holder, ok := c.(block.StoreHolder); ok {
			if store := holder.GetHeldStore(); store != nil {
				infos[i].Store = buildStoreInfo("", store, 0)
			}
		}
	}
	return &s4wave_status.WatchControllersResponse{
		Controllers:     infos,
		ControllerCount: uint32(len(infos)), //nolint:gosec // infos is the bounded response collection.
	}
}

// buildStoreInfo describes store and, below maxStoreDepth, the stores it is
// built from.
func buildStoreInfo(label string, store block.StoreOps, depth int) *s4wave_status.StoreInfo {
	// Describe the store itself.
	info := &s4wave_status.StoreInfo{
		Label: label,
		Type:  fmt.Sprintf("%T", store),
	}
	if ided, ok := store.(interface{ GetID() string }); ok {
		info.Id = ided.GetID()
	}

	// Describe the stores it is built from.
	parts, ok := store.(block.StoreParts)
	if !ok || depth >= maxStoreDepth {
		return info
	}
	for _, part := range parts.GetStoreParts() {
		if part.Store != nil {
			info.Parts = append(info.Parts, buildStoreInfo(part.Label, part.Store, depth+1))
		}
	}
	return info
}

// WatchDirectives streams the list of active directives on change.
//
// The wait channel is taken before each read, so a change during the read
// wakes the next pass.
func (r *StatusResource) WatchDirectives(
	_ *s4wave_status.WatchDirectivesRequest,
	strm s4wave_status.SRPCSystemStatusService_WatchDirectivesStream,
) error {
	ctx := strm.Context()
	var prev *s4wave_status.WatchDirectivesResponse
	for {
		// Take the wait channel, then read the directives.
		waitCh := r.b.GetDirectivesWaitCh()
		infos := buildDirectiveInfos(r.b.GetDirectives())
		resp := &s4wave_status.WatchDirectivesResponse{
			Directives:     infos,
			DirectiveCount: uint32(len(infos)), //nolint:gosec // infos is the bounded response collection.
		}

		// Send the list when it changed, then wait for the next change.
		if prev == nil || !resp.EqualVT(prev) {
			if err := strm.Send(resp); err != nil {
				return err
			}
			prev = resp
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}

// buildDirectiveInfos describes dirs with their references.
// Each directive's id is its position in dirs plus one.
// A reference references its origin directive by that id when the origin is in
// dirs.
func buildDirectiveInfos(dirs []directive.Instance) []*s4wave_status.DirectiveInfo {
	// Number the directives.
	ids := make(map[directive.Instance]uint32, len(dirs))
	for i, d := range dirs {
		ids[d] = uint32(i + 1) //nolint:gosec // dirs is the bounded directive list.
	}

	// Describe each directive and its references.
	infos := make([]*s4wave_status.DirectiveInfo, len(dirs))
	for i, d := range dirs {
		refs := d.GetReferences()
		infoRefs := make([]*s4wave_status.DirectiveReference, len(refs))
		for j, ref := range refs {
			infoRef := &s4wave_status.DirectiveReference{
				OriginControllerId: ref.Origin.ControllerID,
				ConfigKey:          ref.Origin.ConfigKey,
				Weak:               ref.Weak,
			}
			if origin := ref.Origin.Directive; origin != nil {
				infoRef.OriginDirectiveId = ids[origin]
				infoRef.OriginDirectiveIdent = origin.GetDirectiveIdent()
			}
			infoRefs[j] = infoRef
		}
		infos[i] = &s4wave_status.DirectiveInfo{
			Name:       d.GetDirective().GetName(),
			Ident:      d.GetDirectiveIdent(),
			Id:         ids[d],
			References: infoRefs,
		}
	}
	return infos
}

// WatchPlugins streams the plugin instances of every plugin host scheduler
// reachable from the session bus: the root scheduler, when mounted, and the
// scheduler of each running Space runtime. The first snapshot is sent once the
// scheduler lookup is idle, so the stream starts even when no scheduler exists.
func (r *StatusResource) WatchPlugins(
	_ *s4wave_status.WatchPluginsRequest,
	strm s4wave_status.SRPCSystemStatusService_WatchPluginsStream,
) error {
	var prev *s4wave_status.WatchPluginsResponse
	return bldr_plugin.WatchPluginSchedulers(strm.Context(), r.b, func(
		schedulers []bldr_plugin.PluginScheduler,
		snapshots []*bldr_plugin.PluginStatusSnapshot,
	) error {
		resp := buildPluginsResponse(schedulers, snapshots)
		if prev != nil && resp.EqualVT(prev) {
			return nil
		}
		prev = resp
		return strm.Send(resp)
	})
}

// WatchNetworkStats streams the session transport's live bifrost link snapshot.
func (r *StatusResource) WatchNetworkStats(
	_ *s4wave_status.WatchNetworkStatsRequest,
	strm s4wave_status.SRPCSystemStatusService_WatchNetworkStatsStream,
) error {
	ctx := strm.Context()
	var prev *s4wave_status.WatchNetworkStatsResponse
	for {
		resp, waitChs := r.buildNetworkStatsResponse()
		if prev == nil || !resp.EqualVT(prev) {
			if err := strm.Send(resp); err != nil {
				return err
			}
			prev = resp.CloneVT()
		}
		if err := broadcast.WaitAny(ctx, waitChs...); err != nil {
			return err
		}
	}
}

// ReportRecoveryStatus stores renderer-owned runtime recovery facts for status
// composition. The report is volatile diagnostic state. It never mutates
// release, Manifest, package, boot, or asset-serving state.
func (r *StatusResource) ReportRecoveryStatus(
	_ context.Context,
	req *s4wave_status.ReportRecoveryStatusRequest,
) (*s4wave_status.ReportRecoveryStatusResponse, error) {
	// Store a clone of the renderer recovery report, marking a missing status as reported.
	if req == nil {
		return &s4wave_status.ReportRecoveryStatusResponse{}, nil
	}
	next := &s4wave_status.ReportRecoveryStatusRequest{}
	if boot := req.GetBoot(); boot.SizeVT() != 0 {
		next.Boot = boot.CloneVT()
		if next.Boot.Status == "" {
			next.Boot.Status = "reported"
		}
	}
	if asset := req.GetRuntimeAsset(); asset.SizeVT() != 0 {
		next.RuntimeAsset = asset.CloneVT()
		if next.RuntimeAsset.Status == "" {
			next.RuntimeAsset.Status = "reported"
		}
	}
	r.rendererRecoveryCtr.SetValue(next)
	return &s4wave_status.ReportRecoveryStatusResponse{}, nil
}

// WatchRecoveryStatus streams the recorded runtime recovery status snapshots.
func (r *StatusResource) WatchRecoveryStatus(
	_ *s4wave_status.WatchRecoveryStatusRequest,
	strm s4wave_status.SRPCSystemStatusService_WatchRecoveryStatusStream,
) error {
	// Notify the stream when any recovery source changes.
	ctx := strm.Context()
	changeCh := make(chan struct{}, 1)
	notify := func() {
		select {
		case changeCh <- struct{}{}:
		default:
		}
	}

	// Create a child context and launcher watcher for the recovery sources.
	watchCtx, cancel := context.WithCancel(ctx)
	rootPlugins := ccontainer.NewCContainer[*bldr_plugin.PluginStatusSnapshot](nil)
	launcher := spacewave_launcher.NewInfoWatcher(nil, r.b)
	launcher.SetContext(watchCtx)

	// Run owner, renderer, plugin, and launcher watchers and join them on exit.
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		r.watchRecoveryOwnerChanges(watchCtx, notify)
	}()
	go func() {
		defer wg.Done()
		r.watchRecoveryRendererChanges(watchCtx, notify)
	}()
	go func() {
		defer wg.Done()
		watchRecoveryPluginChanges(watchCtx, r.b, rootPlugins, notify)
	}()
	go func() {
		defer wg.Done()
		watchRecoveryLauncherChanges(watchCtx, launcher, notify)
	}()
	defer func() {
		cancel()
		wg.Wait()
	}()

	// Send a recovery snapshot whenever one of those sources changes.
	var last *s4wave_status.RecoveryStatus
	for {
		launcherInfo, _ := launcher.Snapshot()
		status := r.buildRecoveryStatus(launcherInfo, rootPlugins.GetValue().GetManifestRecovery())
		if last == nil || !last.EqualVT(status) {
			if err := strm.Send(&s4wave_status.WatchRecoveryStatusResponse{Status: status}); err != nil {
				return err
			}
			last = status.CloneVT()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changeCh:
		}
	}
}

// watchRecoveryOwnerChanges restarts owner watches when the controller set changes until cancellation.
func (r *StatusResource) watchRecoveryOwnerChanges(ctx context.Context, notify func()) {
	for {
		waitCh := r.controllersWaitCh()
		watchCtx, cancel := context.WithCancel(ctx)
		go r.watchRecoveryPackageChanges(watchCtx, notify)
		select {
		case <-ctx.Done():
			cancel()
			return
		case <-waitCh:
			cancel()
			notify()
		}
	}
}

// watchRecoveryLauncherChanges notifies on each launcher info change until ctx ends.
func watchRecoveryLauncherChanges(
	ctx context.Context,
	launcher *spacewave_launcher.InfoWatcher,
	notify func(),
) {
	for {
		_, waitCh := launcher.Snapshot()
		notify()
		select {
		case <-ctx.Done():
			return
		case <-waitCh:
		}
	}
}

// watchRecoveryPluginChanges publishes the root plugin host's status snapshot
// to rootPlugins until ctx ends.
func watchRecoveryPluginChanges(
	ctx context.Context,
	b bus.Bus,
	rootPlugins *ccontainer.CContainer[*bldr_plugin.PluginStatusSnapshot],
	notify func(),
) {
	_ = bldr_plugin.WatchPluginSchedulers(ctx, b, func(
		schedulers []bldr_plugin.PluginScheduler,
		snapshots []*bldr_plugin.PluginStatusSnapshot,
	) error {
		// Publish the root plugin host snapshot and wake the recovery stream.
		var root *bldr_plugin.PluginStatusSnapshot
		for i, scheduler := range schedulers {
			if scheduler.GetInstanceKey() == "" {
				root = snapshots[i]
				break
			}
		}
		rootPlugins.SetValue(root)
		notify()
		return nil
	})
}

// watchRecoveryRendererChanges watches volatile renderer facts until the status stream ends.
func (r *StatusResource) watchRecoveryRendererChanges(ctx context.Context, notify func()) {
	current := r.rendererRecoveryCtr.GetValue()
	_ = ccontainer.WatchChanges(
		ctx,
		current,
		r.rendererRecoveryCtr,
		func(*s4wave_status.ReportRecoveryStatusRequest) error {
			notify()
			return nil
		},
		nil,
	)
}

// rendererRecoveryStatusEqual compares nullable renderer snapshots by value.
func rendererRecoveryStatusEqual(
	a,
	b *s4wave_status.ReportRecoveryStatusRequest,
) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.EqualVT(b)
}

// controllersWaitCh captures controller-change notification under its owning lock.
func (r *StatusResource) controllersWaitCh() <-chan struct{} {
	var waitCh <-chan struct{}
	r.b.GetControllersBroadcast().HoldLock(func(
		broadcast func(),
		getWaitCh func() <-chan struct{},
	) {
		waitCh = getWaitCh()
	})
	return waitCh
}

// buildPluginsResponse merges the scheduler snapshots into plugin status
// records sorted by Space, plugin, and instance. snapshots[i] belongs to
// schedulers[i].
func buildPluginsResponse(
	schedulers []bldr_plugin.PluginScheduler,
	snapshots []*bldr_plugin.PluginStatusSnapshot,
) *s4wave_status.WatchPluginsResponse {
	var infos []*s4wave_status.PluginInfo
	for i, snapshot := range snapshots {
		if snapshot == nil {
			continue
		}
		schedulerKey := schedulers[i].GetInstanceKey()
		for _, plugin := range snapshot.Plugins {
			infos = append(infos, &s4wave_status.PluginInfo{
				Id:          plugin.GetPluginId(),
				InstanceKey: plugin.GetInstanceKey(),
				State:       pluginStateString(plugin.GetState()),
				SpaceId:     pluginSpaceID(schedulerKey, plugin.GetInstanceKey()),
			})
		}
	}
	slices.SortFunc(infos, func(a, b *s4wave_status.PluginInfo) int {
		return cmp.Or(
			cmp.Compare(a.GetSpaceId(), b.GetSpaceId()),
			cmp.Compare(a.GetId(), b.GetId()),
			cmp.Compare(a.GetInstanceKey(), b.GetInstanceKey()),
		)
	})
	return &s4wave_status.WatchPluginsResponse{
		Plugins:     infos,
		PluginCount: uint32(len(infos)), //nolint:gosec // infos is the bounded response collection.
	}
}

// pluginSpaceID returns the engine ID of the Space a plugin instance serves: the
// Space runtime's scheduler key, or on the root host, an instance key that
// references a Space engine. Empty for system plugins.
func pluginSpaceID(schedulerKey, instanceKey string) string {
	if schedulerKey != "" {
		return schedulerKey
	}
	if strings.HasPrefix(instanceKey, space.SpaceBodyType+"/") {
		return instanceKey
	}
	return ""
}

// networkStatusProvider exposes a transport and its lifecycle. A cloud Session
// has its own transport; the Sessions of a local account share the account's.
type networkStatusProvider interface {
	// GetSessionTransport returns the active transport, or nil.
	GetSessionTransport() *spacewave_transport.SessionTransport
	// GetTransportSnapshotWithWait returns running state and its change channel.
	GetTransportSnapshotWithWait() (bool, <-chan struct{})
}

// buildNetworkStatsResponse projects live transport links into network status records.
func (r *StatusResource) buildNetworkStatsResponse() (*s4wave_status.WatchNetworkStatsResponse, []<-chan struct{}) {
	// Return an empty snapshot when the session has no provider account.
	resp := &s4wave_status.WatchNetworkStatsResponse{}
	if r.sess == nil || r.sess.GetProviderAccount() == nil {
		return resp, nil
	}

	// Prefer the Session's own transport to its account's.
	provider, ok := r.sess.(networkStatusProvider)
	if !ok {
		provider, ok = r.sess.GetProviderAccount().(networkStatusProvider)
	}
	if !ok {
		return resp, nil
	}

	// Read the transport running state and its wait channel.
	transportRunning, transportWaitCh := provider.GetTransportSnapshotWithWait()
	resp.TransportRunning = transportRunning
	waitChs := []<-chan struct{}{transportWaitCh}
	st := provider.GetSessionTransport()
	if st == nil {
		return resp, waitChs
	}

	// Attach the local peer, sorted link snapshots, and their wait channels.
	resp.LocalPeerId = st.GetPeerID().String()
	links, linkWaitChs := st.GetLinkSnapshotsWithWait()
	waitChs = append(waitChs, linkWaitChs...)
	slices.SortFunc(links, compareNetworkLinkSnapshots)
	return buildNetworkStatsResponse(resp, links), waitChs
}

// compareNetworkLinkSnapshots orders links by remote identity and link identifier.
func compareNetworkLinkSnapshots(a, b transport_controller.LinkSnapshot) int {
	if n := cmp.Compare(a.RemotePeerID.String(), b.RemotePeerID.String()); n != 0 {
		return n
	}
	return cmp.Compare(a.LinkID, b.LinkID)
}

// buildNetworkStatsResponse projects live transport links into network status records.
func buildNetworkStatsResponse(
	resp *s4wave_status.WatchNetworkStatsResponse,
	links []transport_controller.LinkSnapshot,
) *s4wave_status.WatchNetworkStatsResponse {
	// Group link snapshots by remote peer.
	peersByID := make(map[string]*s4wave_status.NetworkPeerInfo)
	for _, link := range links {
		peerID := link.RemotePeerID.String()
		peerInfo := peersByID[peerID]
		if peerInfo == nil {
			peerInfo = &s4wave_status.NetworkPeerInfo{PeerId: peerID}
			peersByID[peerID] = peerInfo
		}
		peerInfo.Links = append(peerInfo.Links, &s4wave_status.NetworkLinkInfo{
			LocalPeerId:       link.LocalPeerID.String(),
			RemotePeerId:      peerID,
			LinkId:            link.LinkID,
			TransportId:       link.TransportID,
			RemoteTransportId: link.RemoteTransportID,
		})
	}

	// Sort the peers and record peer and link counts.
	resp.Peers = make([]*s4wave_status.NetworkPeerInfo, 0, len(peersByID))
	for _, peerInfo := range peersByID {
		peerInfo.LinkCount = uint32(len(peerInfo.Links)) //nolint:gosec // links are the bounded peer response collection.
		resp.Peers = append(resp.Peers, peerInfo)
	}
	slices.SortFunc(resp.Peers, func(a, b *s4wave_status.NetworkPeerInfo) int {
		return cmp.Compare(a.GetPeerId(), b.GetPeerId())
	})
	resp.PeerCount = uint32(len(resp.Peers)) //nolint:gosec // peers is the bounded response collection.
	resp.LinkCount = uint32(len(links))      //nolint:gosec // links is the bounded response collection.
	return resp
}

// buildRecoveryStatus combines the launcher info, current owner facts, the root
// plugin host's manifest recovery rows, and volatile renderer facts.
func (r *StatusResource) buildRecoveryStatus(
	launcher *spacewave_launcher.LauncherInfo,
	plugins []*bldr_plugin.PluginManifestRecoveryStatus,
) *s4wave_status.RecoveryStatus {
	renderer := r.rendererRecoveryCtr.GetValue()
	return &s4wave_status.RecoveryStatus{
		Launcher:       buildLauncherRecoveryStatus(launcher),
		Plugins:        plugins,
		NativePackages: r.buildNativePackageRecoveryStatuses(),
		Boot:           buildBrowserBootRecoveryStatus(renderer),
		RuntimeAsset:   buildRuntimeAssetRecoveryStatus(renderer),
	}
}

// buildLauncherRecoveryStatus projects the launcher metadata and update state,
// or returns nil when no launcher is reachable.
func buildLauncherRecoveryStatus(info *spacewave_launcher.LauncherInfo) *s4wave_status.LauncherRecoveryStatus {
	// Return nil when no launcher is reachable, otherwise project its fetch and update state.
	if info == nil {
		return nil
	}
	fetch := info.GetFetchStatus()
	state := info.GetUpdateState()
	daemonState := info.GetDaemonUpdateState()
	return &s4wave_status.LauncherRecoveryStatus{
		SelectedChannelKey:            info.GetDistConfig().ResolvedChannelKey(),
		SelectedConfigRev:             fetch.GetSelectedConfigRev(),
		SelectedConfigSource:          distConfigSourceString(fetch.GetSelectedConfigSource()),
		FetchedConfigRev:              fetch.GetFetchedConfigRev(),
		FetchedConfigSource:           fetch.GetFetchedConfigSource(),
		ReleaseMetadataOutcome:        releaseMetadataOutcomeString(fetch.GetReleaseMetadataOutcome()),
		ReleaseWorldHeadRef:           fetch.GetReleaseWorldHeadRef(),
		SelectedEntrypointManifestId:  fetch.GetSelectedEntrypointManifestId(),
		SelectedEntrypointPlatformId:  fetch.GetSelectedEntrypointPlatformId(),
		SelectedEntrypointManifestRev: fetch.GetSelectedEntrypointManifestRev(),
		SelectedEntrypointManifestRef: fetch.GetSelectedEntrypointManifestRef(),
		UpdatePhase:                   launcherUpdatePhaseString(state.GetPhase()),
		UpdateVersion:                 state.GetVersion(),
		StagedPath:                    state.GetStagedPath(),
		UpdateError:                   state.GetErrorMessage(),
		SelectedCliManifestId:         fetch.GetSelectedCliManifestId(),
		SelectedCliBinaryPath:         fetch.GetSelectedCliBinaryPath(),
		DaemonUpdatePhase:             launcherUpdatePhaseString(daemonState.GetPhase()),
		DaemonUpdateVersion:           daemonState.GetVersion(),
		DaemonStagedPath:              daemonState.GetStagedPath(),
	}
}

// distConfigSourceString formats the selected DistConfig source for diagnostic status.
func distConfigSourceString(source spacewave_launcher.DistConfigSource) string {
	switch source {
	case spacewave_launcher.DistConfigSource_DIST_CONFIG_SOURCE_NONE:
		return "none"
	case spacewave_launcher.DistConfigSource_DIST_CONFIG_SOURCE_STORED:
		return "stored"
	case spacewave_launcher.DistConfigSource_DIST_CONFIG_SOURCE_PACKAGE:
		return "package"
	case spacewave_launcher.DistConfigSource_DIST_CONFIG_SOURCE_EMBEDDED_DEFAULT:
		return "embedded-default"
	case spacewave_launcher.DistConfigSource_DIST_CONFIG_SOURCE_ENDPOINT:
		return "endpoint"
	case spacewave_launcher.DistConfigSource_DIST_CONFIG_SOURCE_PUSH:
		return "push"
	default:
		return ""
	}
}

// releaseMetadataOutcomeString formats the release metadata outcome for diagnostic status.
func releaseMetadataOutcomeString(outcome spacewave_launcher.ReleaseMetadataOutcome) string {
	switch outcome {
	case spacewave_launcher.ReleaseMetadataOutcome_RELEASE_METADATA_OUTCOME_PENDING:
		return "pending"
	case spacewave_launcher.ReleaseMetadataOutcome_RELEASE_METADATA_OUTCOME_IDLE:
		return "idle"
	case spacewave_launcher.ReleaseMetadataOutcome_RELEASE_METADATA_OUTCOME_RESOLVING:
		return "resolving"
	case spacewave_launcher.ReleaseMetadataOutcome_RELEASE_METADATA_OUTCOME_REFRESHING:
		return "refreshing"
	case spacewave_launcher.ReleaseMetadataOutcome_RELEASE_METADATA_OUTCOME_CURRENT:
		return "current"
	case spacewave_launcher.ReleaseMetadataOutcome_RELEASE_METADATA_OUTCOME_DOWNLOADING:
		return "downloading"
	case spacewave_launcher.ReleaseMetadataOutcome_RELEASE_METADATA_OUTCOME_STAGED:
		return "staged"
	case spacewave_launcher.ReleaseMetadataOutcome_RELEASE_METADATA_OUTCOME_ERROR:
		return "error"
	default:
		return ""
	}
}

// launcherUpdatePhaseString formats the launcher update phase for diagnostic status.
func launcherUpdatePhaseString(phase spacewave_launcher.UpdatePhase) string {
	switch phase {
	case spacewave_launcher.UpdatePhase_UPDATE_PHASE_UNKNOWN:
		return "idle"
	case spacewave_launcher.UpdatePhase_UPDATE_PHASE_DOWNLOADING:
		return "downloading"
	case spacewave_launcher.UpdatePhase_UPDATE_PHASE_STAGED:
		return "staged"
	case spacewave_launcher.UpdatePhase_UPDATE_PHASE_APPLYING:
		return "applying"
	case spacewave_launcher.UpdatePhase_UPDATE_PHASE_ERROR:
		return "error"
	default:
		return "unknown"
	}
}

// buildBrowserBootRecoveryStatus copies the renderer boot report or marks it unreported.
func buildBrowserBootRecoveryStatus(
	renderer *s4wave_status.ReportRecoveryStatusRequest,
) *s4wave_status.BrowserBootRecoveryStatus {
	if renderer.GetBoot().SizeVT() == 0 {
		return &s4wave_status.BrowserBootRecoveryStatus{Status: "not-reported"}
	}
	status := renderer.GetBoot().CloneVT()
	if status.Status == "" {
		status.Status = "reported"
	}
	return status
}

// buildRuntimeAssetRecoveryStatus copies the renderer asset report or marks it unreported.
func buildRuntimeAssetRecoveryStatus(
	renderer *s4wave_status.ReportRecoveryStatusRequest,
) *s4wave_status.RuntimeAssetRecoveryStatus {
	if renderer.GetRuntimeAsset().SizeVT() == 0 {
		return &s4wave_status.RuntimeAssetRecoveryStatus{Status: "not-reported"}
	}
	status := renderer.GetRuntimeAsset().CloneVT()
	if status.Status == "" {
		status.Status = "reported"
	}
	return status
}

// formatRecoveryStatusTime formats a recorded recovery timestamp in UTC.
func formatRecoveryStatusTime(ts time.Time) string {
	if ts.IsZero() {
		return ""
	}
	return ts.UTC().Format(time.RFC3339Nano)
}

// pluginStateString formats the plugin lifecycle for diagnostic status.
func pluginStateString(state bldr_plugin.PluginState) string {
	switch state {
	case bldr_plugin.PluginState_PluginState_REQUESTED:
		return "requested"
	case bldr_plugin.PluginState_PluginState_RUNNING:
		return "running"
	default:
		return "unknown"
	}
}

// _ verifies the status service contract.
var _ s4wave_status.SRPCSystemStatusServiceServer = (*StatusResource)(nil)
