package boot

import (
	"context"
	"errors"
	"net"
	"path/filepath"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/s4wave/spacewave/db/block"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_rpc_client "github.com/s4wave/spacewave/db/block/rpc/client"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/net/peer"
	os_image "github.com/s4wave/spacewave/os/image"
	os_system_stager "github.com/s4wave/spacewave/os/system/stager"
	"github.com/sirupsen/logrus"
)

// daemonSocket selects the daemon's socket in its state directory, as
// core/daemon's SocketName does.
const daemonSocket = "spacewave.sock"

// StageReleaseArgs returns the init arguments of the child that stages the
// next release the Device's os/system node serves into the image store in
// system, verified against the signers system and data pin. The console runs
// it as a child because its own process holds the store's read-only handle.
func StageReleaseArgs(system, data string) []string {
	return []string{"stage-release", system, data}
}

// StageReleaseArgsWithBootSet returns stage-release arguments that also invoke
// the board boot-set adapter rooted at bootSetDir whenever /boot-set changes
// between the accepted and trial revisions.
func StageReleaseArgsWithBootSet(system, data, bootSetDir string) []string {
	return []string{"stage-release", system, data, bootSetDir}
}

// RunStageRelease stages one release from the os/system node served by the
// daemon whose state lives under data, with arguments from StageReleaseArgs.
// RunStageRelease reports the image store's revisions to the node, which serves
// the revisions to the Device's update state, then watches the node's release
// continuously in a background goroutine so deletion or replacement cancels
// in-flight copies and boot-set staging immediately. Under a manual or
// maintenance-window reboot policy it copies the revision's blocks and waits at
// ReadyToReboot without publishing the trial root or modifying /boot-set until
// reboot is requested for that same release. It returns nil once the trial is
// published, so the console reboots into it.
func RunStageRelease(args []string) error {
	// Select the store, the daemon's state, optional boot-set dir and the log.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	system, data := args[0], args[1]
	bootSetDir := ""
	if len(args) >= 3 {
		bootSetDir = args[2]
	}

	// Read the revisions a new release must differ from.
	pinned, err := PinSigners(system, data)
	if err != nil {
		return err
	}
	revs, err := readRevisions(ctx, system, pinned)
	if err != nil {
		return err
	}

	// Connect to the node through the daemon's socket.
	conn, err := net.Dial("unix", filepath.Join(data, "daemon", daemonSocket))
	if err != nil {
		return err
	}
	defer conn.Close()
	client, err := srpc.NewClientWithConn(conn, true, nil)
	if err != nil {
		return err
	}
	stager := os_system_stager.NewSRPCStagerClient(client)

	// Report the revisions, and stage nothing while a trial is pending.
	baseReport := revs.report()
	lastReport := baseReport
	if _, err := stager.ReportRevision(ctx, baseReport); err != nil {
		return err
	}
	if revs.trial.auth != nil {
		return errors.New("stage: a trial is pending")
	}
	reportRevision := func(next *os_system_stager.Revision) error {
		// Skip duplicate reports so idle or cancelled transitions stay quiet.
		if lastReport.EqualVT(next) {
			return nil
		}
		if _, err := stager.ReportRevision(ctx, next); err != nil {
			return err
		}
		lastReport = next
		return nil
	}

	// Open the release watch and block store streams, draining WatchRelease in
	// one background goroutine so deletions or replacements cancel in-flight
	// copies and boot-set staging immediately.
	watchCtx, cancelWatch := context.WithCancel(ctx)
	strm, err := stager.WatchRelease(watchCtx, &os_system_stager.WatchReleaseRequest{})
	if err != nil {
		cancelWatch()
		return err
	}
	watcher := newReleaseWatcher(strm, pinned)
	defer func() {
		cancelWatch()
		_ = conn.Close()
		watcher.wait()
	}()
	blocks := block_rpc.NewSRPCBlockStoreClientWithServiceID(client, os_system_stager.BlocksServiceID)

	// Stage the first new release a pinned signer authorized, honoring live
	// cancellation, replacement, and reboot approval holds across every phase.
	var seenVersion uint64
	for {
		resp, ver, err := watcher.waitNext(ctx, seenVersion)
		if err != nil {
			return errors.Join(errors.New("watch release"), err)
		}
		seenVersion = ver

		// Clear any transient hold state when the release object is absent.
		if !hasReleaseAuthorization(resp.GetRelease().GetAuthorization()) {
			if err := reportRevision(baseReport); err != nil {
				return err
			}
			continue
		}

		// Verify the release authorization against the pinned signers.
		signed := resp.GetRelease().GetAuthorization()
		image, _, err := os_image.VerifyImage(signed, pinned)
		if err != nil {
			println("SPACEWAVE_OS_RELEASE_REFUSED " + err.Error())
			if rerr := reportRevision(baseReport); rerr != nil {
				return rerr
			}
			continue
		}

		// Skip the accepted revision or the last revision that rolled back.
		root := image.GetRootRef()
		if skip, err := revs.skipRelease(image); err != nil {
			return err
		} else if skip != "" {
			println("SPACEWAVE_OS_RELEASE_SKIPPED root=" + root.MarshalString() + " reason=" + skip)
			if rerr := reportRevision(baseReport); rerr != nil {
				return rerr
			}
			continue
		}

		// Pre-copy the revision's missing blocks under a context that cancels
		// immediately if the watched release is deleted or replaced.
		copyCtx, releaseCopy := watcher.watchCandidate(ctx, root, false)
		if copyCtx.Err() != nil {
			releaseCopy()
			continue
		}
		if err := reportRevision(&os_system_stager.Revision{
			Accepted: baseReport.GetAccepted(),
			Update:   &os_system_stager.Revision_Staging{Staging: root},
		}); err != nil {
			releaseCopy()
			return err
		}
		src := block_rpc_client.NewBlockStore(blocks, root.GetHash().GetHashType(), true)
		copied, copyErr := CopyRevision(copyCtx, le, system, src, signed, image)
		releaseCopy()

		// Re-check live watched state immediately after CopyRevision so a
		// deleted or replaced release never reports ReadyToReboot or publishes.
		liveResp, stillCurrent, streamErr := watcher.candidateState(root, false)
		if streamErr != nil {
			return errors.Join(errors.New("watch release"), streamErr)
		}
		if !stillCurrent {
			println("SPACEWAVE_OS_RELEASE_COPY_CANCELLED root=" + root.MarshalString())
			continue
		}
		if copyErr != nil {
			return copyErr
		}
		le.Infof("copied release %s; copied %d blocks", root.MarshalString(), copied)

		// Fail closed before ReadyToReboot or PublishTrial when the candidate
		// changes /boot-set while firmware selector updates are disabled or
		// no boot-set directory is configured.
		bootSetChanged, err := bootSetChangedInStore(ctx, le, system, revs.accepted.image, image)
		if err != nil {
			return err
		}
		if bootSetChanged && !BootSetSelectorEnabled() {
			println("SPACEWAVE_OS_BOOT_SET_DISABLED root=" + root.MarshalString())
			return ErrBootSetSelectorDisabled
		}
		if bootSetChanged && bootSetDir == "" {
			return ErrBootSetDirRequired
		}

		// Under a manual or maintenance-window policy, evaluate approval against
		// the live post-copy response (never the stale pre-copy response).
		if liveResp.GetHoldReboot() && !liveResp.GetRebootRequested() {
			if err := reportRevision(&os_system_stager.Revision{
				Accepted: baseReport.GetAccepted(),
				Update:   &os_system_stager.Revision_ReadyToReboot{ReadyToReboot: root},
			}); err != nil {
				return err
			}
			println("SPACEWAVE_OS_READY_TO_REBOOT root=" + root.MarshalString())
			approved, err := watcher.waitApproval(ctx, root)
			if err != nil {
				return errors.Join(errors.New("wait reboot trigger"), err)
			}
			if !approved {
				println("SPACEWAVE_OS_RELEASE_HOLD_CANCELLED root=" + root.MarshalString())
				continue
			}
		}

		// Stage any changed boot set under an approval-guarded context so
		// deletion or replacement aborts staging and cleans up before PublishTrial.
		stageCtx, releaseStage := watcher.watchCandidate(ctx, root, true)
		if stageCtx.Err() != nil {
			releaseStage()
			println("SPACEWAVE_OS_RELEASE_STAGE_CANCELLED root=" + root.MarshalString())
			continue
		}
		var stagedBoot bool
		var stageErr error
		activeBootSetDir := ""
		if BootSetSelectorEnabled() {
			activeBootSetDir = bootSetDir
		}
		if activeBootSetDir != "" {
			stagedBoot, stageErr = stageBootSetFromStore(stageCtx, le, system, activeBootSetDir, revs.accepted.image, image)
		}
		releaseStage()

		// Re-check live watched state and approval immediately before PublishTrial.
		_, stillApproved, streamErr := watcher.candidateState(root, true)
		if streamErr != nil {
			if activeBootSetDir != "" {
				_, _ = reconcileAcceptedBootSet(ctx, le, system, activeBootSetDir, revs.accepted.image)
			}
			return errors.Join(errors.New("watch release"), streamErr)
		}
		if !stillApproved {
			if activeBootSetDir != "" {
				_, _ = reconcileAcceptedBootSet(ctx, le, system, activeBootSetDir, revs.accepted.image)
			}
			println("SPACEWAVE_OS_RELEASE_STAGE_CANCELLED root=" + root.MarshalString())
			continue
		}
		if stageErr != nil {
			return stageErr
		}
		if stagedBoot {
			le.Infof("staged changed boot-set into %s", activeBootSetDir)
		}

		// Publish the approved trial root now that both blocks and boot set are durable.
		if err := PublishTrial(ctx, le, system, signed, image); err != nil {
			if stagedBoot {
				_, _ = reconcileAcceptedBootSet(ctx, le, system, activeBootSetDir, revs.accepted.image)
			}
			return err
		}

		// The trial is published, so the console must reboot into it even when
		// this report fails. The trial's boot reports again.
		if err := reportRevision(&os_system_stager.Revision{
			Accepted: baseReport.GetAccepted(),
			Update:   &os_system_stager.Revision_Trial{Trial: root},
		}); err != nil {
			le.WithError(err).Warn("cannot report the staged trial")
		}
		return nil
	}
}

// releaseWatcher continuously drains a WatchRelease stream in one goroutine,
// exposing the latest response under a broadcast lock and cancelling any active
// candidate context immediately when the release is deleted, replaced, or loses
// approval.
type releaseWatcher struct {
	// pinned holds the pinned signer IDs used to verify incoming releases.
	pinned []peer.ID
	// b guards latest, version, err, closed, and the active candidate hook.
	b broadcast.Broadcast
	// latest is the most recent WatchReleaseResponse received from the stream.
	latest *os_system_stager.WatchReleaseResponse
	// version increments on every WatchReleaseResponse received.
	version uint64
	// err holds the terminal stream error once closed is true.
	err error
	// closed reports whether the reader goroutine has exited.
	closed bool

	// candidateRoot is the active candidate being copied or boot-set staged.
	candidateRoot *block.BlockRef
	// requireApproved requires the active candidate to remain approved as well
	// as current (used during boot-set staging).
	requireApproved bool
	// cancelCandidate cancels the active candidate's context on invalidation.
	cancelCandidate context.CancelFunc

	// done closes when the background stream reader goroutine exits.
	done chan struct{}
}

// newReleaseWatcher starts one goroutine draining strm until it ends. Callers
// must cancel strm's context and call wait() before returning.
func newReleaseWatcher(
	strm os_system_stager.SRPCStager_WatchReleaseClient,
	pinned []peer.ID,
) *releaseWatcher {
	w := &releaseWatcher{
		pinned: pinned,
		done:   make(chan struct{}),
	}
	go w.run(strm)
	return w
}

// run reads WatchRelease responses until strm returns an error, waking waiters
// and cancelling any invalidated candidate immediately.
func (w *releaseWatcher) run(strm os_system_stager.SRPCStager_WatchReleaseClient) {
	defer close(w.done)
	for {
		resp, err := strm.Recv()
		l := w.b.Lock()
		if err != nil {
			w.err = err
			w.closed = true
			if w.cancelCandidate != nil {
				w.cancelCandidate()
			}
			l.Broadcast()
			l.Unlock()
			return
		}
		w.latest = resp
		w.version++
		if w.cancelCandidate != nil && !w.matchesLocked(w.candidateRoot, w.requireApproved) {
			w.cancelCandidate()
		}
		l.Broadcast()
		l.Unlock()
	}
}

// wait blocks until the background reader goroutine exits.
func (w *releaseWatcher) wait() {
	<-w.done
}

// matchesLocked reports whether w.latest verifies under w.pinned for root (and
// is approved when requireApproved is true). The caller must hold w.b.
func (w *releaseWatcher) matchesLocked(root *block.BlockRef, requireApproved bool) bool {
	// Verify the latest response still authorizes root (and approval if required).
	if w.latest == nil || !hasReleaseAuthorization(w.latest.GetRelease().GetAuthorization()) {
		return false
	}
	img, _, err := os_image.VerifyImage(w.latest.GetRelease().GetAuthorization(), w.pinned)
	if err != nil || !img.GetRootRef().EqualsRef(root) {
		return false
	}
	if requireApproved && w.latest.GetHoldReboot() && !w.latest.GetRebootRequested() {
		return false
	}
	return true
}

// waitNext blocks until a response newer than afterVersion arrives or the
// stream closes.
func (w *releaseWatcher) waitNext(
	ctx context.Context,
	afterVersion uint64,
) (*os_system_stager.WatchReleaseResponse, uint64, error) {
	// Wait on the broadcast channel until version advances or the stream ends.
	for {
		l := w.b.Lock()
		if w.version > afterVersion {
			resp, ver := w.latest, w.version
			l.Unlock()
			return resp, ver, nil
		}
		if w.closed {
			err := w.err
			l.Unlock()
			return nil, afterVersion, err
		}
		ch := l.WaitCh()
		l.Unlock()
		select {
		case <-ctx.Done():
			return nil, afterVersion, ctx.Err()
		case <-ch:
		}
	}
}

// watchCandidate derives a child context from ctx that is cancelled immediately
// if w.latest no longer matches root (or loses approval when requireApproved is
// true). If w.latest is already invalidated, the returned context is cancelled
// immediately. Callers must invoke the returned release function.
func (w *releaseWatcher) watchCandidate(
	ctx context.Context,
	root *block.BlockRef,
	requireApproved bool,
) (context.Context, func()) {
	// Atomically verify current state and register the cancellation hook.
	candCtx, cancel := context.WithCancel(ctx)
	l := w.b.Lock()
	if w.closed || !w.matchesLocked(root, requireApproved) {
		l.Unlock()
		cancel()
		return candCtx, func() {}
	}

	// Register the active candidate hook and return its cleanup closure.
	w.candidateRoot = root
	w.requireApproved = requireApproved
	w.cancelCandidate = cancel
	l.Unlock()
	return candCtx, func() {
		// Detach the candidate hook and cancel the derived context.
		rl := w.b.Lock()
		w.candidateRoot = nil
		w.requireApproved = false
		w.cancelCandidate = nil
		rl.Unlock()
		cancel()
	}
}

// candidateState returns the latest response and whether it still matches root
// (and approval when requireApproved is true), or the stream error if closed.
func (w *releaseWatcher) candidateState(
	root *block.BlockRef,
	requireApproved bool,
) (*os_system_stager.WatchReleaseResponse, bool, error) {
	// Snapshot latest state under the broadcast lock.
	l := w.b.Lock()
	defer l.Unlock()
	if w.closed {
		return nil, false, w.err
	}
	return w.latest, w.matchesLocked(root, requireApproved), nil
}

// waitApproval waits until root is approved (or policy no longer holds reboots)
// or the watched release changes.
func (w *releaseWatcher) waitApproval(ctx context.Context, root *block.BlockRef) (bool, error) {
	// Observe live updates without polling until approved, cancelled, or closed.
	for {
		l := w.b.Lock()
		if !w.matchesLocked(root, false) {
			if w.closed {
				err := w.err
				l.Unlock()
				return false, err
			}
			l.Unlock()
			return false, nil
		}
		// Return immediately if the release was approved or the stream ended.
		if w.matchesLocked(root, true) {
			l.Unlock()
			return true, nil
		}
		if w.closed {
			err := w.err
			l.Unlock()
			return false, err
		}
		ch := l.WaitCh()
		l.Unlock()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-ch:
		}
	}
}

// hasReleaseAuthorization reports whether signed carries any authorization
// payload, avoiding protobuf3 sub-message nil comparisons.
func hasReleaseAuthorization(signed *peer.SignedMsg) bool {
	return len(signed.GetData()) > 0 || len(signed.GetSignature().GetSigData()) > 0
}

// skipRelease returns why image needs no staging, or "" when it does: it is
// the accepted revision, or the trial that last rolled back, which would roll
// back again.
func (r *revisions) skipRelease(image *bucket.ObjectRef) (string, error) {
	// Skip the running revision.
	root := image.GetRootRef()
	if root.EqualsRef(r.accepted.image.GetRootRef()) {
		return "accepted", nil
	}

	// Skip the trial that last rolled back.
	record, err := rolledBackRecord(root)
	if err != nil {
		return "", err
	}
	if record.Ref.EqualsRef(r.rolledBack) {
		return "rolled-back", nil
	}
	return "", nil
}

// stageBootSetFromStore reconciles any prior boot-set state against accepted
// first (refusing to overwrite unpromoted accepted or ambiguous data), then
// opens read-only UnixFS views of accepted and trial inside system's image
// store and invokes the detected board adapter when /boot-set changed.
func stageBootSetFromStore(
	ctx context.Context,
	le *logrus.Entry,
	system, bootSetDir string,
	accepted, trial *bucket.ObjectRef,
) (bool, error) {
	// Require explicit opt-in before reconciling or writing any FAT boot set.
	if !BootSetSelectorEnabled() {
		return false, ErrBootSetSelectorDisabled
	}

	// Refuse to overwrite an unpromoted accepted boot set or ambiguous data.
	if _, err := reconcileAcceptedBootSet(ctx, le, system, bootSetDir, accepted); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	// Open the image store read-only to inspect both revision trees.
	vol, err := volume_s4db.NewVolume(ctx, le, &volume_s4db.Config{
		Path:          filepath.Join(system, "image.s4wave"),
		NoGenerateKey: true,
		ReadOnly:      true,
	})
	if err != nil {
		return false, err
	}
	defer vol.Close() //nolint:errcheck

	// Open UnixFS handles for the accepted and trial image roots.
	openHandle := func(ref *bucket.ObjectRef) (*unixfs.FSHandle, error) {
		// Return nil for an absent image ref, else open a read-only handle.
		if ref.GetRootRef().GetEmpty() {
			return nil, nil
		}
		cs, err := imageCursor(ctx, le, vol, ref)
		if err != nil {
			return nil, err
		}
		fs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, cs, nil)
		h, err := unixfs.NewFSHandle(fs)
		if err != nil {
			fs.Release()
			return nil, err
		}
		return h, nil
	}
	accHandle, err := openHandle(accepted)
	if err != nil {
		return false, err
	}
	if accHandle != nil {
		defer accHandle.Release()
	}
	trialHandle, err := openHandle(trial)
	if err != nil {
		return false, err
	}
	if trialHandle != nil {
		defer trialHandle.Release()
	}

	// Stage the changed boot set with durable provenance through the board adapter.
	adapter, err := selectBootSetAdapter(bootSetDir)
	if err != nil {
		return false, err
	}
	return StageBootSetIfChangedForRoot(ctx, accHandle, trialHandle, trial.GetRootRef().MarshalString(), adapter)
}

// selectBootSetAdapter chooses Pi4BootSetAdapter when bootSetDir holds a
// Raspberry Pi 4 FAT32 boot partition and DirectoryBootSetAdapter otherwise.
func selectBootSetAdapter(bootSetDir string) (BootSetAdapter, error) {
	return selectSlotBootSetAdapter(bootSetDir)
}
