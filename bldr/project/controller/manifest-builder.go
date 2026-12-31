//go:build !js

package bldr_project_controller

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/promise"
	b58 "github.com/mr-tron/base58/base58"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	manifest_builder_controller "github.com/s4wave/spacewave/bldr/manifest/builder/controller"
	"github.com/s4wave/spacewave/bldr/manifest/builder/resultworld"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

const (
	manifestBuildBufferedStoreMaxPendingEntries = 16384
	manifestBuildBufferedStoreMaxPendingBytes   = 512 << 20
	manifestBuildBufferedStoreDrainBatchEntries = 1024
)

// manifestBuilderHost is what a manifest build needs from the project it runs
// in: the current config and access to its remotes.
type manifestBuilderHost interface {
	// GetConfig returns the current project controller config.
	GetConfig() *Config
	// WaitRemote retains a remote and waits for its world engine.
	WaitRemote(ctx context.Context, remoteID string) (world.Engine, *RemoteRef, error)
}

// manifestBuilderTracker tracks a running manifest build controller.
type manifestBuilderTracker struct {
	// le is the logger.
	le *logrus.Entry
	// bus is the controller bus.
	bus bus.Bus
	// host is the project the build runs in.
	host manifestBuilderHost
	// publisher receives the tracker's status.
	publisher *statusPublisher
	// conf is the manifest builder config.
	conf *ManifestBuilderConfig
	// manifestConf is the project's config of the manifest, without the
	// build's override.
	manifestConf atomic.Pointer[bldr_project.ManifestConfig]
	// deps are the manifests that provide the web packages it excludes. It is
	// nil until the running build has read its inputs, and set after
	// manifestConf.
	deps atomic.Pointer[[]string]
	// remoteConf is the remote config.
	remoteConf atomic.Pointer[bldr_project.RemoteConfig]
	// resultPromiseCtr contains the result of the compilation.
	resultPromiseCtr *promise.PromiseContainer[*ManifestBuilderResult]
	// statusMtx guards status.
	statusMtx sync.Mutex
	// status is the latest build status.
	status ManifestBuilderStatus
}

// NewManifestBuilderConfig constructs a new ManifestBuilderConfig.
func NewManifestBuilderConfig(manifestID, buildType, platformID, remoteID string) *ManifestBuilderConfig {
	return &ManifestBuilderConfig{
		ManifestId: manifestID,
		BuildType:  buildType,
		PlatformId: platformID,
		RemoteId:   remoteID,
	}
}

// NewManifestBuilderConfigWithTargetPlatforms constructs a new ManifestBuilderConfig with target platform IDs.
func NewManifestBuilderConfigWithTargetPlatforms(manifestID, buildType, platformID, remoteID string, targetPlatformIDs []string) *ManifestBuilderConfig {
	return &ManifestBuilderConfig{
		ManifestId:        manifestID,
		BuildType:         buildType,
		PlatformId:        platformID,
		RemoteId:          remoteID,
		TargetPlatformIds: targetPlatformIDs,
	}
}

// bufferedStoreSettingsTx is implemented by world transactions that
// accept buffered store settings.
type bufferedStoreSettingsTx interface {
	// SetBufferedStoreSettings bounds the transaction's pending store writes.
	SetBufferedStoreSettings(*block.BufferedStoreSettings)
}

// configureManifestBuildTransactionBuffer applies the manifest build
// buffered store settings to a transaction that supports them.
func configureManifestBuildTransactionBuffer(tx world.Tx) {
	bufferedTx, ok := tx.(bufferedStoreSettingsTx)
	if !ok {
		return
	}
	bufferedTx.SetBufferedStoreSettings(&block.BufferedStoreSettings{
		MaxPendingEntries: manifestBuildBufferedStoreMaxPendingEntries,
		MaxPendingBytes:   manifestBuildBufferedStoreMaxPendingBytes,
		DrainBatchEntries: manifestBuildBufferedStoreDrainBatchEntries,
	})
}

// UnmarshalManifestBuilderConfigB58 unmarshals a b58 manifest builder config.
func UnmarshalManifestBuilderConfigB58(str string) (*ManifestBuilderConfig, error) {
	// Decode the b58 bytes and unmarshal the config.
	m := &ManifestBuilderConfig{}
	data, err := b58.Decode(str)
	if err != nil {
		return nil, err
	}
	if err := m.UnmarshalVT(data); err != nil {
		return nil, err
	}
	return m, nil
}

// MarshalB58 marshals the conf to a b58 string.
func (m *ManifestBuilderConfig) MarshalB58() string {
	dat, _ := m.MarshalVT()
	return b58.Encode(dat)
}

// Validate validates the config.
func (m *ManifestBuilderConfig) Validate() error {
	// Validate the manifest ID and build policy.
	if err := bldr_manifest.ValidateManifestID(m.GetManifestId(), false); err != nil {
		return err
	}
	if err := m.GetBuildPolicy().Validate(); err != nil {
		return err
	}

	// Require a parseable platform ID and a remote ID.
	if m.GetPlatformId() == "" {
		return bldr_manifest.ErrEmptyPlatformID
	}
	if _, err := bldr_platform.ParsePlatform(m.GetPlatformId()); err != nil {
		return errors.Wrap(err, "platform_id")
	}
	if m.GetRemoteId() == "" {
		return bldr_project.ErrEmptyRemoteID
	}
	return nil
}

// NewManifestBuilderResult constructs a new ManifestBuilderResult.
func NewManifestBuilderResult(
	builderConf *bldr_manifest_builder.BuilderConfig,
	builderRes *bldr_manifest_builder.BuilderResult,
) *ManifestBuilderResult {
	return &ManifestBuilderResult{
		BuilderConfig: builderConf,
		BuilderResult: builderRes,
	}
}

// newManifestBuilderRoutine constructs the keyed routine and tracker for a
// manifest builder key.
func (c *Controller) newManifestBuilderRoutine(key string) (keyed.Routine, *manifestBuilderTracker) {
	// note: the key is always produced by MarshalB58 of a validated config,
	// so decoding cannot fail.
	conf, _ := UnmarshalManifestBuilderConfigB58(key)
	tr := newManifestBuilderTracker(c.le, c.bus, c, &c.publisher, conf)
	return tr.execute, tr
}

// newManifestBuilderTracker constructs a queued tracker for the build conf
// that runs in host and publishes its status to publisher.
func newManifestBuilderTracker(
	le *logrus.Entry,
	b bus.Bus,
	host manifestBuilderHost,
	publisher *statusPublisher,
	conf *ManifestBuilderConfig,
) *manifestBuilderTracker {
	tr := &manifestBuilderTracker{
		le:               le,
		bus:              b,
		host:             host,
		publisher:        publisher,
		conf:             conf,
		resultPromiseCtr: promise.NewPromiseContainer[*ManifestBuilderResult](),
	}
	tr.status = tr.newStatus(ManifestBuilderStatusStateQueued, "queued", "")
	return tr
}

// failWithError marks the tracker as failed with an error.
func (t *manifestBuilderTracker) failWithError(err error) {
	t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "builder removed", err)
	t.resultPromiseCtr.SetResult(nil, err)
}

// SetManifestBuilderLifecycleStatus applies builder-controller lifecycle status.
func (t *manifestBuilderTracker) SetManifestBuilderLifecycleStatus(
	status manifest_builder_controller.ManifestBuilderLifecycleStatus,
) {
	// Copy the builder lifecycle fields into the current status.
	next := t.currentManifestBuilderStatus()
	next.CacheHit = status.CacheHit
	next.FullRebuild = status.FullRebuild
	next.HotRebuild = status.HotRebuild
	next.WatchedFileCount = status.WatchedFileCount
	next.DependencyRebuildReason = status.DependencyRebuildReason
	next.Summary = status.Summary
	next.Error = status.Error

	// Map the lifecycle state onto the tracker's status state.
	switch status.State {
	case manifest_builder_controller.ManifestBuilderLifecycleStateQueued:
		next.State = ManifestBuilderStatusStateQueued
	case manifest_builder_controller.ManifestBuilderLifecycleStateRunning:
		next.State = ManifestBuilderStatusStateRunning
	case manifest_builder_controller.ManifestBuilderLifecycleStateDone:
		next.State = ManifestBuilderStatusStateDone
	case manifest_builder_controller.ManifestBuilderLifecycleStateError:
		next.State = ManifestBuilderStatusStateError
	}
	t.storeManifestBuilderStatus(next)
}

// execute executes the tracker. A failure before or beside the builder's own
// results resolves the result promise too, so no observer waits on.
func (t *manifestBuilderTracker) execute(ctx context.Context) (rerr error) {
	// Publish an error the builder did not deliver.
	var buildErr error
	defer func() {
		if rerr != nil && rerr != buildErr && ctx.Err() == nil {
			t.resultPromiseCtr.SetResult(nil, rerr)
		}
	}()

	// Reset the result promise and mark the tracker as resolving the remote. A
	// configuration update restarts a build that has not read its inputs yet.
	t.resultPromiseCtr.SetPromise(nil)
	t.deps.Store(nil)
	t.setManifestBuilderStatus(ManifestBuilderStatusStateRunning, "resolving remote", nil)

	// build remote handle
	worldEng, remoteRef, err := t.host.WaitRemote(ctx, t.conf.GetRemoteId())
	if err != nil {
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "resolve remote", err)
		return err
	}
	defer remoteRef.Release()
	t.remoteConf.Store(remoteRef.GetRemoteConfig())

	// Set the manifest metadata fields.
	meta := bldr_manifest.NewManifestMeta(
		t.conf.GetManifestId(),
		bldr_manifest.ToBuildType(t.conf.GetBuildType()),
		t.conf.GetPlatformId(),
		0,
	)

	// Revision lookup and the compiler must use the same platform identity.
	meta, _, err = meta.Resolve()
	if err != nil {
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "resolve platform", err)
		return err
	}
	manifestID := meta.GetManifestId()

	// Reject an empty manifest ID.
	if manifestID == "" {
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "validate manifest", bldr_manifest.ErrEmptyManifestID)
		return bldr_manifest.ErrEmptyManifestID
	}

	// ensure that the platform id is clean
	platformIDPath := path.Clean(meta.GetPlatformId())
	if strings.HasPrefix(platformIDPath, "..") {
		err := errors.Errorf("invalid platform id: %s", meta.GetPlatformId())
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "validate platform", err)
		return err
	}

	// ctrlConf is the current controller config
	ctrlConf := t.host.GetConfig()

	// build paths
	buildWorkingPath := filepath.Join(ctrlConf.GetWorkingPath(), "build", platformIDPath, manifestID)
	distSrcPath := filepath.Join(ctrlConf.GetWorkingPath(), "src")

	// load plugin config from project config
	projectConfig := ctrlConf.GetProjectConfig()
	manifestConfig := projectConfig.GetManifests()[manifestID].CloneVT()
	if manifestConfig == nil {
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "load manifest config", bldr_project.ErrManifestConfNotFound)
		return bldr_project.ErrManifestConfNotFound
	}

	// Explicit builds must also respect the manifest's platform declaration.
	if !manifestConfig.SupportsPlatform(meta.GetPlatformId()) {
		err := errors.Errorf("manifest %s does not support platform %s", manifestID, meta.GetPlatformId())
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "validate manifest platform", err)
		return err
	}

	// Apply the build-specific compiler configuration after platform selection.
	if err := applyBuilderConfigOverride(manifestConfig, manifestID, t.conf.GetBuilderConfigOverride()); err != nil {
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "apply builder config override", err)
		return err
	}
	meta.Description = manifestConfig.GetDescription()
	meta.Background = manifestConfig.GetBackground()
	meta.NodeTypeIds = manifestConfig.GetNodeTypeIds()
	meta.OpTypeIds = manifestConfig.GetOpTypeIds()

	// determine plugin rev from previous version
	rev := manifestConfig.GetRev()
	platformID := meta.GetPlatformId()
	remoteConf := remoteRef.GetRemoteConfig()
	storeObjKey, storeLinkObjKeys := remoteConf.CleanupLinkObjectKeys()
	var startupBuilderResult *bldr_manifest_builder.BuilderResult

	// Open a read-write World transaction with the manifest build buffers.
	tx, err := worldEng.NewTransaction(ctx, true)
	if err != nil {
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "open world transaction", err)
		return err
	}
	configureManifestBuildTransactionBuffer(tx)

	// create the plugin host key if it doesn't exist.
	createdStore, err := bldr_manifest_world.CreateManifestStore(ctx, tx, storeObjKey)
	if err != nil {
		tx.Discard()
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "create manifest store", err)
		return err
	}

	// Commit a freshly created store, otherwise collect the existing
	// manifests and their startup build result.
	var existingManifests []*bldr_manifest_world.CollectedManifest
	if createdStore {
		if err := tx.Commit(ctx); err != nil {
			t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "commit manifest store", err)
			return err
		}
	} else {
		// Follow only the store edges labelled with this manifest ID. The
		// store retains every earlier manifest for startup validation, so a
		// full traversal would decode them all for each builder.
		existingManifests, _, err = bldr_manifest_world.CollectStartupManifestsForManifestID(
			ctx,
			tx,
			manifestID,
			[]string{platformID},
			storeLinkObjKeys...,
		)
		if err != nil {
			tx.Discard()
			t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "collect manifests", err)
			return err
		}
		if len(existingManifests) != 0 {
			existingManifest := existingManifests[0]
			worldBuildResult, _, err := resultworld.LookupManifestBuildResult(ctx, tx, existingManifest.ManifestKey)
			if err != nil && !errors.Is(err, world.ErrObjectNotFound) {
				t.le.WithError(err).
					WithField("manifest-id", t.conf.GetManifestId()).
					Warn("failed to load world-backed startup build result, falling back to rebuild")
			}
			if worldBuildResult != nil && !worldBuildResult.GetManifest().EqualVT(existingManifest.Manifest) {
				t.le.WithField("manifest-id", t.conf.GetManifestId()).
					Warn("world-backed startup build result manifest mismatch, falling back to rebuild")
				worldBuildResult = nil
			}
			if worldBuildResult != nil && !worldBuildResult.GetManifestRef().GetManifestRef().EqualVT(existingManifest.ManifestRef) {
				t.le.WithField("manifest-id", t.conf.GetManifestId()).
					Warn("world-backed startup build result manifest ref mismatch, falling back to rebuild")
				worldBuildResult = nil
			}
			if worldBuildResult != nil {
				startupBuilderResult = worldBuildResult.CloneVT()
				t.le.WithFields(logrus.Fields{
					"manifest-id":   t.conf.GetManifestId(),
					"manifest-rev":  startupBuilderResult.GetManifest().GetMeta().GetRev(),
					"build-type":    t.conf.GetBuildType(),
					"platform-id":   t.conf.GetPlatformId(),
					"remote-id":     t.conf.GetRemoteId(),
					"startup-state": "world",
				}).Debug("loaded world-backed startup build result")
			}
			if worldBuildResult == nil {
				startupBuilderResult = bldr_manifest_builder.NewBuilderResult(
					existingManifest.Manifest.CloneVT(),
					existingManifest.ManifestRef.Clone(),
					bldr_manifest_builder.NewInputManifest(nil, nil),
				)
			}
		}
		tx.Discard()
	}

	// Advance the revision past any existing manifest's revision.
	if len(existingManifests) != 0 {
		existingManifest := existingManifests[0]
		if existingRev := existingManifest.GetRev(); existingRev >= rev {
			rev = existingRev + 1
		}
	}

	// A plugin depends on the providers of the web packages it excludes. The
	// built manifest records them for the plugin host, which holds each
	// provider while the consumer runs.
	webPkgDeps := resolveWebPkgDeps(t.le, projectConfig.GetManifests())
	if cycle := findDepCycle(webPkgDeps, manifestID); len(cycle) != 0 {
		err := errors.Errorf("plugin dependency cycle: %s", strings.Join(cycle, " -> "))
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "resolve plugin dependencies", err)
		return err
	}
	deps := webPkgDeps[manifestID]
	t.manifestConf.Store(projectConfig.GetManifests()[manifestID])
	t.deps.Store(&deps)
	providedWebPkgs := resolveProvidedWebPkgs(t.le, manifestID, manifestConfig.GetBuilder())

	// build plugin manifest metadata and builder config
	meta.Rev = rev
	manifestBuilderConf := &bldr_manifest_builder.BuilderConfig{
		ProjectId:         projectConfig.GetId(),
		ManifestMeta:      meta,
		EngineId:          remoteConf.GetEngineId(),
		PeerId:            remoteConf.GetPeerId(),
		LinkObjectKeys:    storeLinkObjKeys,
		DistSourcePath:    distSrcPath,
		WorkingPath:       buildWorkingPath,
		SourcePath:        ctrlConf.GetSourcePath(),
		TargetPlatformIds: t.conf.GetTargetPlatformIds(),
		BuildPolicy:       t.conf.GetBuildPolicy().CloneVT(),
		Deps:              deps,
		WebPkgs:           providedWebPkgs,
	}
	builderConf := manifest_builder_controller.NewConfig(
		manifestBuilderConf,
		manifestConfig.GetBuilder(),
		ctrlConf.GetBuildBackoff(),
		ctrlConf.GetWatch(),
		startupBuilderResult,
	)

	// Run the builder controller and republish each build it finishes. A
	// watching build stays up through a failed build, and the next source
	// change rebuilds the failed build. A finite build ends with its first
	// failure.
	t.setManifestBuilderStatus(ManifestBuilderStatusStateRunning, "starting builder controller", nil)
	watch := ctrlConf.GetWatch()
	err = manifest_builder_controller.FollowBuilder(
		ctx,
		t.bus,
		builderConf,
		func(builderCtrl *manifest_builder_controller.Controller) {
			builderCtrl.SetManifestBuilderLifecycleSink(t)
			t.setManifestBuilderStatus(ManifestBuilderStatusStateQueued, "waiting for builder result", nil)
		},
		func(result *bldr_manifest_builder.BuilderResult, err error) error {
			if err != nil {
				t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "build failed", err)
				t.resultPromiseCtr.SetResult(nil, err)
				if watch {
					return nil
				}
				buildErr = err
				return err
			}
			t.setManifestBuilderStatus(ManifestBuilderStatusStateDone, "build complete", nil)
			t.resultPromiseCtr.SetResult(NewManifestBuilderResult(manifestBuilderConf, result), nil)
			return nil
		},
	)
	if ctx.Err() != nil {
		t.setManifestBuilderStatus(ManifestBuilderStatusStateCanceled, "build canceled", ctx.Err())
		return context.Canceled
	}
	if err != nil && err != buildErr {
		t.setManifestBuilderStatus(ManifestBuilderStatusStateError, "start builder controller", err)
	}
	return err
}

// applyBuilderConfigOverride applies a build-scoped builder config override to
// a manifest config. REPLACE semantics: the override's config bytes overwrite
// the manifest's static builder config. The override's controller id is
// ignored because the manifest's declared builder id always wins. If the
// override's Rev is non-zero, it replaces the builder rev. A nil override or
// an override with empty config bytes is a no-op.
func applyBuilderConfigOverride(
	manifestConfig *bldr_project.ManifestConfig,
	manifestID string,
	override *configset_proto.ControllerConfig,
) error {
	// A nil override or empty config bytes is a no-op.
	if override == nil {
		return nil
	}
	overrideBytes := override.GetConfig()
	if len(overrideBytes) == 0 {
		return nil
	}

	// Replace the builder config bytes and optionally the builder rev.
	builder := manifestConfig.GetBuilder()
	if builder == nil {
		return errors.Errorf("manifest %s: builder_config_override set but manifest has no builder", manifestID)
	}
	builder.Config = slices.Clone(overrideBytes)
	if overrideRev := override.GetRev(); overrideRev != 0 {
		builder.Rev = overrideRev
	}
	return nil
}

// setManifestBuilderStatus updates the status state and summary.
func (t *manifestBuilderTracker) setManifestBuilderStatus(
	state ManifestBuilderStatusState,
	summary string,
	err error,
) {
	// Set the state and summary, recording or clearing the error text.
	next := t.currentManifestBuilderStatus()
	next.State = state
	next.Summary = summary
	if err != nil {
		next.Error = err.Error()
	} else {
		next.Error = ""
	}
	t.storeManifestBuilderStatus(next)
}

// currentManifestBuilderStatus returns the current status snapshot.
func (t *manifestBuilderTracker) currentManifestBuilderStatus() ManifestBuilderStatus {
	t.statusMtx.Lock()
	status := t.status
	t.statusMtx.Unlock()
	return status
}

// refreshManifestBuilderStatusMeta re-reads identity and target fields
// from the controller and republishes the status.
func (t *manifestBuilderTracker) refreshManifestBuilderStatusMeta() {
	next := t.currentManifestBuilderStatus()
	next.BuildTargetIDs = t.publisher.getBuildTargets(t.conf.MarshalB58())
	next.TargetPlatformIDs = slices.Clone(t.conf.GetTargetPlatformIds())
	t.storeManifestBuilderStatus(next)
}

// storeManifestBuilderStatus stores and publishes the status.
func (t *manifestBuilderTracker) storeManifestBuilderStatus(status ManifestBuilderStatus) {
	t.statusMtx.Lock()
	t.status = status
	t.statusMtx.Unlock()
	t.publishManifestBuilderStatus()
}

// publishManifestBuilderStatus publishes the current status to the sink.
func (t *manifestBuilderTracker) publishManifestBuilderStatus() {
	// Publish the current status to the sink when one is attached.
	t.publisher.publishManifestBuilderStatus(t.currentManifestBuilderStatus())
}

// newStatus builds the initial status for this tracker from its config.
func (t *manifestBuilderTracker) newStatus(
	state ManifestBuilderStatusState,
	summary string,
	errText string,
) ManifestBuilderStatus {
	buildTargetIDs := t.publisher.getBuildTargets(t.conf.MarshalB58())
	return ManifestBuilderStatus{
		ID:                t.conf.MarshalB58(),
		BuildTargetIDs:    buildTargetIDs,
		ManifestID:        t.conf.GetManifestId(),
		PlatformID:        t.conf.GetPlatformId(),
		TargetPlatformIDs: slices.Clone(t.conf.GetTargetPlatformIds()),
		BuildType:         t.conf.GetBuildType(),
		RemoteID:          t.conf.GetRemoteId(),
		State:             state,
		Summary:           summary,
		Error:             errText,
	}
}

// _ is a type assertion
var _ manifest_builder_controller.ManifestBuilderLifecycleSink = (*manifestBuilderTracker)(nil)
