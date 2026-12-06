package plugin_host_scheduler

import (
	"context"
	"fmt"
	"slices"

	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	"github.com/s4wave/spacewave/db/background"
	"github.com/s4wave/spacewave/db/block"
	bucket "github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	trace "github.com/s4wave/spacewave/db/traceutil"
)

// manifestCopyClass is the startup-copy scheduling decision for a
// manifest: immediate, deferred to a ready gate, or suppressed.
type manifestCopyClass string

const (
	// manifestCopyClassImmediate permits copying without a readiness wait.
	manifestCopyClassImmediate manifestCopyClass = "immediate"
	// manifestCopyClassAfterExecuteReady waits for this plugin to start.
	manifestCopyClassAfterExecuteReady manifestCopyClass = "after-execute-ready"
	// manifestCopyClassAfterStartupGroupReady waits for the startup group.
	manifestCopyClassAfterStartupGroupReady manifestCopyClass = "after-startup-group-ready"
	// manifestCopyClassSuppressed excludes the source bucket from local copying.
	manifestCopyClassSuppressed manifestCopyClass = "suppressed"
)

// manifestCopyPhase is the lifecycle phase of one manifest copy.
type manifestCopyPhase string

const (
	// manifestCopyPhaseSelected identifies an accepted copy candidate.
	manifestCopyPhaseSelected manifestCopyPhase = "selected"
	// manifestCopyPhaseWaiting waits for the plugin's running capability.
	manifestCopyPhaseWaiting manifestCopyPhase = "waiting-for-running"
	// manifestCopyPhaseWaitingForStartupGroup waits for startup demand to settle.
	manifestCopyPhaseWaitingForStartupGroup manifestCopyPhase = "waiting-for-startup-group"
	// manifestCopyPhaseWaitingForAdmission waits for a background job run slot.
	manifestCopyPhaseWaitingForAdmission manifestCopyPhase = "waiting-for-admission"
	// manifestCopyPhaseCopying owns an active materialization attempt.
	manifestCopyPhaseCopying manifestCopyPhase = "copying"
	// manifestCopyPhaseDone reports completed copying and publication.
	manifestCopyPhaseDone manifestCopyPhase = "done"
	// manifestCopyPhaseFailed reports a failed attempt to the retry owner.
	manifestCopyPhaseFailed manifestCopyPhase = "failed"
	// manifestCopyPhaseSuppressed reports a configured copy exclusion.
	manifestCopyPhaseSuppressed manifestCopyPhase = "suppressed"
)

// manifestCopyStatus tracks the copy state and identities for one
// manifest.
type manifestCopyStatus struct {
	// phase describes the current copy attempt.
	phase manifestCopyPhase
	// class records the readiness or exclusion policy used for selection.
	class manifestCopyClass
	// manifestRef identifies the selected manifest snapshot.
	manifestRef string
	// sourceBucketID identifies the bucket supplying encoded source blocks.
	sourceBucketID string
	// destinationBucketID identifies the local copy destination.
	destinationBucketID string
	// sourceIdentity distinguishes source account and storage ownership.
	sourceIdentity manifestCopyIdentity
	// destinationIdentity distinguishes destination account and ownership.
	destinationIdentity manifestCopyIdentity
	// stats captures the most recently observed copy accounting.
	stats bucket_lookup.ObjectCopyStats
}

// classifyManifestCopy decides the startup-copy class for a manifest
// snapshot.
func (t *pluginInstance) classifyManifestCopy(manifestSnapshot *bldr_manifest.ManifestSnapshot) manifestCopyClass {
	// Honor explicit bucket exclusions before considering readiness gates.
	if t == nil || manifestSnapshot == nil {
		return manifestCopyClassImmediate
	}
	if t.c != nil && t.c.conf != nil {
		ref := manifestSnapshot.GetManifestRef()
		if ref != nil &&
			ref.GetBucketId() != "" &&
			slices.Contains(t.c.conf.GetNoCopyBucketIds(), ref.GetBucketId()) {
			return manifestCopyClassSuppressed
		}
	}

	// Startup-group readiness precedes the selected plugin's running state.
	gate := t.c.getManifestCopyGate()
	if gate != nil && !gate.IsReady() {
		return manifestCopyClassAfterStartupGroupReady
	}

	// Wait only when this exact executable is selected but not running yet.
	if t.executePluginRoutine == nil || t.runningPluginCtr == nil {
		return manifestCopyClassImmediate
	}
	execState := t.executePluginRoutine.GetState()
	if execState == nil || execState.manifestSnapshot == nil {
		return manifestCopyClassImmediate
	}
	if !bldr_manifest_world.ManifestObjectRefsSameExecutable(execState.manifestSnapshot.GetManifestRef(), manifestSnapshot.GetManifestRef()) {
		return manifestCopyClassImmediate
	}
	if t.runningPluginCtr.GetValue() != nil {
		return manifestCopyClassImmediate
	}
	return manifestCopyClassAfterExecuteReady
}

// setManifestCopyStatus stores a new status for the manifest copy.
func (t *pluginInstance) setManifestCopyStatus(
	phase manifestCopyPhase,
	class manifestCopyClass,
	manifestSnapshot *bldr_manifest.ManifestSnapshot,
	accounting *manifestCopyAccounting,
	stats bucket_lookup.ObjectCopyStats,
) {
	// Discard observations belonging to a superseded accounting selection.
	if t == nil ||
		t.manifestCopyStatus == nil ||
		accounting == nil ||
		t.manifestCopyAccounting.Load() != accounting {
		return
	}

	// Publish one immutable snapshot of identity and observed progress.
	var ref string
	if manifestSnapshot != nil && manifestSnapshot.GetManifestRef() != nil {
		ref = manifestSnapshot.GetManifestRef().MarshalString()
	}
	status := &manifestCopyStatus{
		phase:               phase,
		class:               class,
		manifestRef:         ref,
		stats:               accounting.apply(stats),
		sourceBucketID:      accounting.sourceBucketID,
		destinationBucketID: accounting.destinationBucketID,
		sourceIdentity:      accounting.sourceIdentity,
		destinationIdentity: accounting.destinationIdentity,
	}
	t.manifestCopyStatus.SetValue(status)
}

// setDownloadManifestState updates the download routine's state.
func (t *pluginInstance) setDownloadManifestState(
	ctx context.Context,
	manifestSnapshot *bldr_manifest.ManifestSnapshot,
	destinationBucketID string,
) bool {
	// Select the requested snapshot unless local copying is disabled.
	if t.c.conf.GetDisableCopyManifest() {
		return false
	}
	if t.classifyManifestCopy(manifestSnapshot) != manifestCopyClassSuppressed {
		_, changed, _, _ := t.downloadManifestRoutine.SetState(manifestSnapshot)
		return changed
	}

	// A suppressed request clears demand and publishes its exclusion reason.
	_, changed, _, _ := t.downloadManifestRoutine.SetState(nil)
	ref := manifestSnapshot.GetManifestRef()
	accounting := t.setManifestCopySelection(
		ctx,
		manifestSnapshot,
		ref.GetBucketId(),
		destinationBucketID,
	)
	trace.Log(ctx, "manifest-copy-phase", string(manifestCopyPhaseSuppressed))
	trace.Log(ctx, "manifest-copy-class", string(manifestCopyClassSuppressed))
	t.setManifestCopyStatus(
		manifestCopyPhaseSuppressed,
		manifestCopyClassSuppressed,
		manifestSnapshot,
		accounting,
		bucket_lookup.ObjectCopyStats{},
	)
	t.emitManifestCopyStartupMark(manifestCopyPhaseSuppressed, bucket_lookup.ObjectCopyStats{}, accounting)
	return changed
}

// waitForManifestCopyReady waits until the manifest copy is ready to use.
func (t *pluginInstance) waitForManifestCopyReady(
	ctx context.Context,
	class manifestCopyClass,
	manifestSnapshot *bldr_manifest.ManifestSnapshot,
	accounting *manifestCopyAccounting,
) error {
	switch class {
	case manifestCopyClassImmediate, manifestCopyClassSuppressed:
		return nil
	case manifestCopyClassAfterExecuteReady:
		ctx, task := trace.NewTask(ctx, "bldr/plugin-host-scheduler/download-manifest/wait-for-startup-execute-ready")
		defer task.End()
		t.logPluginAccountingFields(ctx)
		logManifestSnapshotAccountingFields(ctx, "download", manifestSnapshot)

		t.setManifestCopyStatus(manifestCopyPhaseWaiting, class, manifestSnapshot, accounting, bucket_lookup.ObjectCopyStats{})
		t.emitManifestCopyStartupMark(manifestCopyPhaseWaiting, bucket_lookup.ObjectCopyStats{}, accounting)
		_, err := t.runningPluginCtr.WaitValue(ctx, nil)
		return err
	case manifestCopyClassAfterStartupGroupReady:
		ctx, task := trace.NewTask(ctx, "bldr/plugin-host-scheduler/download-manifest/wait-for-startup-group-ready")
		defer task.End()
		t.logPluginAccountingFields(ctx)
		logManifestSnapshotAccountingFields(ctx, "download", manifestSnapshot)

		t.setManifestCopyStatus(manifestCopyPhaseWaitingForStartupGroup, class, manifestSnapshot, accounting, bucket_lookup.ObjectCopyStats{})
		t.emitManifestCopyStartupMark(manifestCopyPhaseWaitingForStartupGroup, bucket_lookup.ObjectCopyStats{}, accounting)
		gate := t.c.getManifestCopyGate()
		if gate == nil {
			return nil
		}
		return gate.WaitReady(ctx)
	default:
		return errors.Errorf("unknown manifest copy class: %q", class)
	}
}

// checkDownloadManifestCurrent verifies the context is still live and the
// manifest is still the download routine's selected request, returning
// context.Canceled for a replaced request. The routine is nil in
// direct-executor tests that bypass selection. The equality check applies
// only when the routine exists.
func (t *pluginInstance) checkDownloadManifestCurrent(
	ctx context.Context,
	manifestSnapshot *bldr_manifest.ManifestSnapshot,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.downloadManifestRoutine == nil {
		return nil
	}
	if selected := t.downloadManifestRoutine.GetState(); selected == nil || !selected.EqualVT(manifestSnapshot) {
		return context.Canceled
	}
	return nil
}

// execDownloadManifest copies manifest blocks from the source bucket to the
// world bucket. It waits for the copy's readiness class, then runs the copy as
// a background job and returns once the job is done. The job owns retry of a
// failed copy. An error here is a rejected snapshot or a failed wait.
func (t *pluginInstance) execDownloadManifest(
	ctx context.Context,
	manifestSnapshot *bldr_manifest.ManifestSnapshot,
) (rerr error) {
	// Report a rejected snapshot or failed wait through the plugin status owner.
	defer func() {
		if rerr != nil {
			trace.Log(ctx, "manifest-copy-phase", "error")
		}
		t.c.recordPluginStatusError(t.pluginID, t.instanceKey, "download plugin manifest", rerr)
	}()

	// Ignore absent requests and configured exclusions without touching storage.
	if t.c.conf.GetDisableCopyManifest() ||
		manifestSnapshot == nil ||
		manifestSnapshot.GetManifestRef() == nil ||
		t.classifyManifestCopy(manifestSnapshot) == manifestCopyClassSuppressed {
		return nil
	}

	// Validate the selected snapshot before acquiring copy resources.
	ctx, task := trace.NewTask(ctx, "bldr/plugin-host-scheduler/download-manifest")
	defer task.End()
	ref := manifestSnapshot.GetManifestRef()
	blockRef := ref.GetRootRef()
	if blockRef.GetEmpty() {
		return errors.New("manifest ref has empty root block ref")
	}
	var manifestMeta *bldr_manifest.ManifestMeta
	if !t.c.conf.GetDisableStoreManifest() {
		manifestMeta = manifestSnapshot.GetManifest().GetMeta()
		if err := manifestMeta.Validate(false); err != nil {
			return errors.Wrap(err, "manifest snapshot metadata")
		}
	}

	// Keep selection and failure accounting tied to this manifest generation.
	class := t.classifyManifestCopy(manifestSnapshot)
	accounting := t.manifestCopyAccountingForExecution(ctx, manifestSnapshot)
	trace.Log(ctx, "manifest-copy-phase", "selection")
	defer func() {
		if rerr != nil {
			stats := accounting.apply(bucket_lookup.ObjectCopyStats{})
			t.setManifestCopyStatus(manifestCopyPhaseFailed, class, manifestSnapshot, accounting, stats)
			t.emitManifestCopyStartupMarkWithError(manifestCopyPhaseFailed, stats, accounting, rerr.Error())
		}
	}()
	t.logPluginAccountingFields(ctx)
	trace.Log(ctx, "startup-fetch-kind", "background-manifest-dag-copy")
	trace.Log(ctx, "manifest-copy-class", string(class))

	// Preserve foreground startup priority before entering the copy queue.
	if err := t.waitForManifestCopyReady(ctx, class, manifestSnapshot, accounting); err != nil {
		return err
	}

	// Run the copy as a background job: it starts when a background run slot
	// is free, its fetches yield to foreground reads, and the job retries a
	// failed attempt. The copying phase starts only after admission.
	t.setManifestCopyStatus(manifestCopyPhaseWaitingForAdmission, class, manifestSnapshot, accounting, bucket_lookup.ObjectCopyStats{})
	t.emitManifestCopyStartupMark(manifestCopyPhaseWaitingForAdmission, bucket_lookup.ObjectCopyStats{}, accounting)
	jobKey := fmt.Sprintf("bldr/plugin-manifest-copy/%p/%s", t, ref.MarshalString())
	return background.ExRunJob(ctx, t.c.bus, jobKey, func(ctx context.Context) error {
		err := t.copyManifest(ctx, manifestSnapshot, class, manifestMeta)
		t.c.recordPluginStatusError(t.pluginID, t.instanceKey, "download plugin manifest", err)
		return err
	})
}

// copyManifest runs one attempt of copying the manifest DAG into the World
// bucket, storing its local reference, and syncing. The job key identifies the
// plugin instance and manifest, so no other instance shares the attempt.
func (t *pluginInstance) copyManifest(
	ctx context.Context,
	manifestSnapshot *bldr_manifest.ManifestSnapshot,
	class manifestCopyClass,
	manifestMeta *bldr_manifest.ManifestMeta,
) (rerr error) {
	// Report a failed attempt against the current selection's accounting.
	ctx, task := trace.NewTask(ctx, "bldr/plugin-host-scheduler/download-manifest/attempt")
	defer task.End()
	le := t.le
	ref := manifestSnapshot.GetManifestRef()
	accounting := t.manifestCopyAccountingForExecution(ctx, manifestSnapshot)
	var copyStats bucket_lookup.ObjectCopyStats
	defer func() {
		if rerr != nil {
			if !errors.Is(rerr, context.Canceled) {
				le.WithError(rerr).Warnf("manifest copy failed for %s", t.pluginID)
			}
			copyStats = accounting.apply(copyStats)
			t.setManifestCopyStatus(manifestCopyPhaseFailed, class, manifestSnapshot, accounting, copyStats)
			t.emitManifestCopyStartupMarkWithError(manifestCopyPhaseFailed, copyStats, accounting, rerr.Error())
		}
	}()

	// Another request may have replaced this one while the job waited.
	if err := t.checkDownloadManifestCurrent(ctx, manifestSnapshot); err != nil {
		return err
	}

	// Mark the admitted attempt and resolve its World storage owner.
	materializerCtx, materializerTask := trace.NewTask(ctx, "bldr/plugin-host-scheduler/materializer")
	trace.Log(materializerCtx, "materializer-phase", "start")
	defer func() {
		trace.Log(materializerCtx, "materializer-phase", "end")
		materializerTask.End()
	}()
	t.setManifestCopyStatus(manifestCopyPhaseCopying, class, manifestSnapshot, accounting, bucket_lookup.ObjectCopyStats{})
	t.emitManifestCopyStartupMark(manifestCopyPhaseCopying, bucket_lookup.ObjectCopyStats{}, accounting)
	ws, err := t.c.worldStateCtr.WaitValue(ctx, nil)
	if err != nil {
		return err
	}

	// Stage the copy until the manifest reference is stored.
	stage, err := ws.StageWorldState(ctx)
	if err != nil {
		return err
	}
	defer stage.Release()

	// Build cursors outside AccessWorldState so source reads and destination
	// block writes cannot wait while holding a world-state access.
	dest, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		return err
	}
	defer dest.Release()
	src, err := bldr_manifest_world.FollowObjectRefReadOnly(ctx, dest, ref)
	if err != nil {
		return err
	}
	defer src.Release()

	// Record the source and destination bucket IDs in the copy accounting.
	srcBucketID := src.GetOpArgs().GetBucketId()
	destBucketID := dest.GetOpArgs().GetBucketId()
	accounting = t.updateManifestCopyBuckets(ctx, accounting, srcBucketID, destBucketID)
	trace.Log(ctx, "world-bucket-id", destBucketID)
	trace.Log(ctx, "source-bucket-id", srcBucketID)

	// Skip materialization when the selected manifest already lives in the
	// destination bucket so bldr-materializer never spawns on a warm local hit.
	if srcBucketID != "" && srcBucketID == destBucketID {
		le.Debugf("manifest already local in bucket %s; skipping copy", destBucketID)
		t.setManifestCopyStatus(manifestCopyPhaseDone, class, manifestSnapshot, accounting, copyStats)
		t.emitManifestCopyStartupMark(manifestCopyPhaseDone, copyStats, accounting)
		return nil
	}
	le.Infof("copying manifest DAG from bucket %s to %s", srcBucketID, destBucketID)

	// Copy the manifest DAG: through the materializer plugin when
	// configured, otherwise with the in-process copy engine. A failed RPC
	// must not fall back to native copying. The scheduler routine owns
	// retry.
	copyCtx, copyTask := trace.NewTask(ctx, "bldr/plugin-host-scheduler/download-manifest/copy-dag")
	copyCtx = block.WithReadAhead(copyCtx, materializerReadAhead)
	trace.Log(copyCtx, "accounting-phase", "decode-verify-deserialize-block-publish")

	// Copy through the materializer plugin when configured, otherwise with
	// the in-process copy engine.
	var localRef *bucket.ObjectRef
	var stats bucket_lookup.ObjectCopyStats
	if pluginID := t.c.conf.GetMaterializerPluginId(); pluginID != "" {
		localRef, stats, err = t.c.materializeManifest(copyCtx, pluginID, dest, src, t.c.conf.manifestCopyConcurrency())
	} else {
		localRef, stats, err = bucket_lookup.CopyObjectToBucketWithStats(
			copyCtx,
			dest,
			src,
			bldr_manifest.NewManifestBlock,
			t.c.conf.manifestCopyConcurrency(),
			false,
			nil,
		)
	}

	// Apply the copy statistics and end the copy task before failing.
	copyStats = accounting.apply(stats)
	copyTask.End()
	if err != nil {
		return errors.Wrap(err, "copy manifest block DAG")
	}
	logObjectRefAccountingFields(ctx, "local-manifest", localRef)

	// The request may have been replaced while the copy ran. Publication
	// applies only to the selected manifest.
	if err := t.checkDownloadManifestCurrent(ctx, manifestSnapshot); err != nil {
		return err
	}

	// Store the copied manifest reference in the World unless disabled.
	if !t.c.conf.GetDisableStoreManifest() {
		storeCtx, storeTask := trace.NewTask(ctx, "bldr/plugin-host-scheduler/download-manifest/store-local-ref")
		trace.Log(storeCtx, "accounting-phase", "world-op-store-local-manifest-ref")
		trace.Log(storeCtx, "manifest-copy-phase", "local-ref-publication")
		manifestKey := bldr_manifest.NewManifestArtifactKey(localRef)
		if err := bldr_manifest_world.ExStoreManifestOp(
			storeCtx,
			ws,
			t.c.peerID,
			manifestKey,
			[]string{t.c.objKey},
			bldr_manifest.NewManifestRef(manifestMeta, localRef),
		); err != nil {
			storeTask.End()
			return errors.Wrap(err, "store local manifest ref")
		}
		storeTask.End()
	}

	// Fence copied blocks and the new manifest reference before reporting done.
	syncCtx, syncTask := trace.NewTask(ctx, "bldr/plugin-host-scheduler/download-manifest/sync")
	trace.Log(syncCtx, "accounting-phase", "world-sync-block-barrier-and-head-commit")
	synced, syncErr := ws.Sync(syncCtx)
	if syncErr != nil {
		syncTask.End()
		return errors.Wrap(syncErr, "sync local manifest blocks")
	}

	// Record the destination durable bytes for an untransformed durable sync.
	if synced && dest.GetTransformer() == nil {
		copyStats.DestinationDurableBytes = copyStats.LogicalSourceBytes
		copyStats.DestinationDurableBytesKnown = true
	}
	trace.Logf(syncCtx, "destination-durable-bytes", "%d", copyStats.DestinationDurableBytes)
	trace.Logf(syncCtx, "destination-durable-bytes-known", "%t", copyStats.DestinationDurableBytesKnown)
	trace.Log(syncCtx, "manifest-copy-phase", "sync-complete")
	syncTask.End()

	// Publish terminal accounting only after the storage fence succeeds.
	copyStats = accounting.apply(copyStats)
	t.setManifestCopyStatus(manifestCopyPhaseDone, class, manifestSnapshot, accounting, copyStats)
	t.emitManifestCopyStartupMark(manifestCopyPhaseDone, copyStats, accounting)
	le.Info("manifest download complete")
	return nil
}
