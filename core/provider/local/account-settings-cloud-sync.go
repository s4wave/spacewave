package provider_local

import (
	"bytes"
	"context"
	"slices"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider "github.com/s4wave/spacewave/core/provider"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/volume"
)

type accountSettingsSyncSource int

const (
	accountSettingsSyncSourceLocal accountSettingsSyncSource = iota + 1
	accountSettingsSyncSourceCloud
)

// accountSettingsSyncEvent is the replayed settings of one side.
type accountSettingsSyncEvent struct {
	// source is the side the settings came from.
	source accountSettingsSyncSource
	// settings are the settings after the side's last operation.
	settings *account_settings.AccountSettings
	// opCount is the number of operations the side's replay placed. The side
	// with more operations wins a sync.
	opCount int
}

func (a *ProviderAccount) setLinkedCloudAccountID(cloudAccountID string) {
	if a.accountSettingsCloudSync == nil {
		return
	}
	a.accountSettingsCloudSync.SetState(cloudAccountID)
}

func defaultLinkedCloudAccountLoader(ctx context.Context, a *ProviderAccount) (string, error) {
	return a.loadLinkedCloudAccountID(ctx)
}

func (a *ProviderAccount) runLinkedCloudAccountDiscovery(ctx context.Context) error {
	linkedCloudAccountID, err := a.t.p.linkedCloudAccountLoader(ctx, a)
	if err != nil {
		return err
	}
	a.setLinkedCloudAccountID(linkedCloudAccountID)
	return nil
}

// loadLinkedCloudAccountID reads the linked cloud account from Session metadata.
func (a *ProviderAccount) loadLinkedCloudAccountID(ctx context.Context) (string, error) {
	// Retain the Session object store while reading its link metadata.
	objStoreHandle, _, diRef, err := volume.ExBuildObjectStoreAPI(
		ctx,
		a.t.p.b,
		false,
		SessionObjectStoreID(a.GetProviderID(), a.GetAccountID()),
		a.vol.GetID(),
		nil,
	)
	if err != nil {
		return "", errors.Wrap(err, "mount session object store")
	}
	defer diRef.Release()

	// Stop at the first nonempty cloud link in the Session metadata.
	var linkedCloudAccountID string
	stopErr := errors.New("linked cloud account id found")
	err = kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStoreHandle.GetObjectStore().NewTransaction(ctx, false)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			// Keep the link found by this transaction attempt.
			var attemptLinkedCloudAccountID string
			err := tx.ScanPrefix(ctx, []byte{}, func(key, value []byte) error {
				if !bytes.HasSuffix(key, []byte("/linked-cloud")) || len(value) == 0 {
					return nil
				}
				attemptLinkedCloudAccountID = string(value)
				return stopErr
			})
			if err != nil && !errors.Is(err, stopErr) {
				return errors.Wrap(err, "scan session object store")
			}
			linkedCloudAccountID = attemptLinkedCloudAccountID
			return nil
		},
	)
	if err != nil {
		return "", err
	}
	return linkedCloudAccountID, nil
}

func findLinkedCloudSessionRef(
	entries []*session.SessionListEntry,
	cloudAccountID string,
) *session.SessionRef {
	for _, entry := range entries {
		ref := entry.GetSessionRef()
		providerRef := ref.GetProviderResourceRef()
		if providerRef.GetProviderId() == "spacewave" &&
			providerRef.GetProviderAccountId() == cloudAccountID {
			return ref
		}
	}
	return nil
}

func waitForLinkedCloudSessionRef(
	ctx context.Context,
	ctrl session.SessionController,
	cloudAccountID string,
) (*session.SessionRef, error) {
	for {
		var waitCh <-chan struct{}
		ctrl.GetSessionBroadcast().HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			waitCh = getWaitCh()
		})
		entries, err := ctrl.ListSessions(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "list sessions")
		}
		if ref := findLinkedCloudSessionRef(entries, cloudAccountID); ref != nil {
			return ref, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-waitCh:
		}
	}
}

// runAccountSettingsCloudSync runs the account-settings cloud-sync routine.
// A non-retryable cloud error stops the routine instead of entering the retry
// backoff, so a permanent rejection of GET or POST on the account-settings
// shared object cannot loop. Unauthenticated errors stay retriable: the
// reauthentication flow owns them and the next attempt succeeds after it.
// Access-gated errors stay retriable too: role, subscription, or access
// state may change while the account stays linked, and the routine's
// account-state waits recover once the role, subscription, or access state
// changes. Deletion and blocked states do not recover through this loop. The
// existing account lifecycle owns them.
func (a *ProviderAccount) runAccountSettingsCloudSync(
	ctx context.Context,
	cloudAccountID string,
) error {
	err := a.syncAccountSettingsToCloud(ctx, cloudAccountID)
	if accountSettingsSyncTerminalError(err) {
		a.t.p.le.WithField("routine", "account-settings-cloud-sync").
			WithError(err).
			Warn("permanent error syncing account settings, stopping until link changes")
		return nil
	}
	return err
}

// accountSettingsSyncTerminalError reports whether an error from the
// account-settings cloud-sync routine must stop the retry loop instead of
// backing off and retrying. Access-gated errors are excluded: role,
// subscription, or access state may change while the account stays linked,
// so the loop keeps backing off until the correction lands. Deletion and
// blocked states are owned by the existing account lifecycle, not by this
// loop.
func accountSettingsSyncTerminalError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if clouderror.IsUnauth(err) || clouderror.IsAccessGated(err) {
		return false
	}
	return clouderror.IsNonRetryable(err)
}

// syncAccountSettingsToCloud mirrors the local account settings into the
// settings of the linked cloud account cloudAccountID until ctx ends or the
// cloud Session locks.
func (a *ProviderAccount) syncAccountSettingsToCloud(
	ctx context.Context,
	cloudAccountID string,
) error {
	// Mount the local account settings.
	localRef, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return errors.Wrap(err, "get local account settings ref")
	}
	localSO, relLocalSO, err := a.MountSharedObject(ctx, localRef, nil)
	if err != nil {
		return errors.Wrap(err, "mount local account settings")
	}
	defer relLocalSO()

	// Find the linked cloud Session.
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(
		ctx,
		a.t.p.b,
		"",
		false,
		nil,
	)
	if err != nil {
		return errors.Wrap(err, "lookup session controller")
	}
	defer sessionCtrlRef.Release()
	cloudSessionRef, err := waitForLinkedCloudSessionRef(ctx, sessionCtrl, cloudAccountID)
	if err != nil {
		return errors.Wrap(err, "wait for linked cloud session")
	}

	// Mount the cloud Session.
	cloudSession, cloudSessionDiRef, err := session.ExMountSession(
		ctx,
		a.t.p.b,
		cloudSessionRef,
		false,
		nil,
	)
	if err != nil {
		return errors.Wrap(err, "mount cloud session")
	}
	if cloudSession == nil || cloudSessionDiRef == nil {
		return errors.New("cloud session not available")
	}
	defer cloudSessionDiRef.Release()

	// Stop syncing when the cloud Session locks.
	syncCtx, syncCancel := context.WithCancel(ctx)
	defer syncCancel()
	errCh := make(chan error, 3)
	go func() {
		err := cloudSession.WatchLockState(syncCtx, func(_ session.SessionLockMode, locked bool) {
			if locked {
				syncCancel()
			}
		})
		if err != nil && syncCtx.Err() == nil {
			errCh <- errors.Wrap(err, "watch cloud session lock state")
		}
	}()

	// Access the cloud provider account.
	provAcc, provAccRef, err := provider.ExAccessProviderAccount(
		syncCtx,
		a.t.p.b,
		"spacewave",
		cloudAccountID,
		false,
		nil,
	)
	if err != nil {
		return errors.Wrap(err, "access cloud provider account")
	}

	// Retain the mount while its authenticated dependents are live. A lock
	// cancels those dependents before releasing the mount for a fresh tracker.
	defer provAccRef.Release()

	// Only a Spacewave cloud account holds the settings.
	swAcc, ok := provAcc.(*provider_spacewave.ProviderAccount)
	if !ok {
		return errors.New("unexpected cloud provider account type")
	}

	// Mount the cloud account settings.
	cloudRef, err := waitForCloudAccountSettingsRef(syncCtx, swAcc)
	if err != nil {
		return err
	}
	cloudSO, relCloudSO, err := swAcc.MountSharedObject(syncCtx, cloudRef, nil)
	if err != nil {
		return errors.Wrap(err, "mount cloud account settings")
	}
	defer relCloudSO()

	// Access the local and cloud settings states.
	localCtr, relLocalCtr, err := localSO.AccessSharedObjectState(syncCtx, nil)
	if err != nil {
		return errors.Wrap(err, "access local account settings state")
	}
	defer relLocalCtr()
	cloudCtr, relCloudCtr, err := cloudSO.AccessSharedObjectState(syncCtx, nil)
	if err != nil {
		return errors.Wrap(err, "access cloud account settings state")
	}
	defer relCloudCtr()

	// Feed every change of either state to one event loop.
	evCh := make(chan accountSettingsSyncEvent)
	go watchAccountSettingsSyncState(
		syncCtx,
		localCtr,
		accountSettingsSyncSourceLocal,
		evCh,
		errCh,
	)
	go watchAccountSettingsSyncState(
		syncCtx,
		cloudCtr,
		accountSettingsSyncSourceCloud,
		evCh,
		errCh,
	)

	// Track the latest settings and operation count of each side.
	var (
		localSettings *account_settings.AccountSettings
		localOpCount  int
		localReady    bool

		cloudSettings *account_settings.AccountSettings
		cloudOpCount  int
		cloudReady    bool
	)

	// Reconcile whenever either side changes or the cloud permits writes.
	writeAllowed, accountCh := loadCloudAccountSettingsSyncState(swAcc)
	for {
		select {
		case <-syncCtx.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			return errors.New("cloud session locked")
		case err := <-errCh:
			return err
		case <-accountCh:
			writeAllowed, accountCh = loadCloudAccountSettingsSyncState(swAcc)
			if writeAllowed && localReady && cloudReady {
				if err := syncAccountSettingsState(
					syncCtx,
					localSettings,
					cloudSettings,
					cloudSO,
				); err != nil {
					return err
				}
			}
		case ev := <-evCh:
			switch ev.source {
			case accountSettingsSyncSourceLocal:
				localSettings = ev.settings
				localOpCount = ev.opCount
				localReady = true
			case accountSettingsSyncSourceCloud:
				cloudSettings = ev.settings
				cloudOpCount = ev.opCount
				cloudReady = true
			}
			if !localReady || !cloudReady {
				continue
			}
			if localOpCount >= cloudOpCount {
				if !writeAllowed {
					continue
				}
				if err := syncAccountSettingsState(
					syncCtx,
					localSettings,
					cloudSettings,
					cloudSO,
				); err != nil {
					return err
				}
				continue
			}
			if err := syncAccountSettingsState(
				syncCtx,
				cloudSettings,
				localSettings,
				localSO,
			); err != nil {
				return err
			}
		}
	}
}

func waitForCloudAccountSettingsRef(
	ctx context.Context,
	swAcc *provider_spacewave.ProviderAccount,
) (*sobject.SharedObjectRef, error) {
	for {
		state, err := swAcc.GetAccountState(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "get cloud account state")
		}
		if ref := buildCloudAccountSettingsRefFromState(swAcc, state); ref != nil {
			return ref, nil
		}
		if state.GetSubscriptionStatus().IsWriteAllowed() {
			ref, err := swAcc.GetAccountSettingsRef(ctx)
			if err != nil {
				return nil, errors.Wrap(err, "ensure cloud account settings")
			}
			return ref, nil
		}

		ch := swAcc.ReadAccountState(nil)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ch:
		}
	}
}

func buildCloudAccountSettingsRefFromState(
	swAcc *provider_spacewave.ProviderAccount,
	state *api.AccountStateResponse,
) *sobject.SharedObjectRef {
	if state == nil {
		return nil
	}
	for _, binding := range state.GetAccountSobjectBindings() {
		if binding.GetPurpose() != account_settings.BindingPurpose {
			continue
		}
		if binding.GetState() != api.AccountSObjectBindingState_ACCOUNT_SOBJECT_BINDING_STATE_READY {
			return nil
		}
		return sobject.NewSharedObjectRef(
			swAcc.GetProviderID(),
			swAcc.GetAccountID(),
			binding.GetSoId(),
			provider_spacewave.SobjectBlockStoreID(binding.GetSoId()),
		)
	}
	return nil
}

func loadCloudAccountSettingsSyncState(
	swAcc *provider_spacewave.ProviderAccount,
) (bool, <-chan struct{}) {
	var (
		writeAllowed bool
		ch           <-chan struct{}
	)
	ch = swAcc.ReadAccountState(func() {
		if state := swAcc.AccountStateSnapshot(); state != nil {
			writeAllowed = state.GetSubscriptionStatus().IsWriteAllowed()
		}
	})
	return writeAllowed, ch
}

func watchAccountSettingsSyncState(
	ctx context.Context,
	ctr ccontainer.Watchable[sobject.SharedObjectStateSnapshot],
	source accountSettingsSyncSource,
	evCh chan<- accountSettingsSyncEvent,
	errCh chan<- error,
) {
	var prev sobject.SharedObjectStateSnapshot
	for {
		next, err := ctr.WaitValueChange(ctx, prev, nil)
		if err != nil {
			if ctx.Err() == nil {
				errCh <- err
			}
			return
		}
		prev = next
		settings, opCount, err := readAccountSettingsSyncState(ctx, next)
		if err != nil {
			errCh <- err
			return
		}
		select {
		case <-ctx.Done():
			return
		case evCh <- accountSettingsSyncEvent{
			source:   source,
			settings: settings,
			opCount:  opCount,
		}:
		}
	}
}

// readAccountSettingsSyncState replays snap and returns its settings and the
// number of operations replay placed.
func readAccountSettingsSyncState(
	ctx context.Context,
	snap sobject.SharedObjectStateSnapshot,
) (*account_settings.AccountSettings, int, error) {
	// Fold the operations over the checkpoint and decode the settings.
	res, err := sobject.Fold(ctx, snap, account_settings.ProcessAccountSettingsOps)
	if err != nil {
		return nil, 0, errors.Wrap(err, "replay account settings")
	}
	settings := &account_settings.AccountSettings{}
	if err := settings.UnmarshalVT(res.StateData); err != nil {
		return nil, 0, errors.Wrap(err, "unmarshal account settings")
	}
	return settings, len(res.Outcomes), nil
}

// syncAccountSettingsState writes the operations that bring target to source
// into targetSO.
func syncAccountSettingsState(
	ctx context.Context,
	source *account_settings.AccountSettings,
	target *account_settings.AccountSettings,
	targetSO sobject.SharedObject,
) error {
	ops, err := buildAccountSettingsSyncOps(source, target)
	if err != nil {
		return err
	}
	for _, opData := range ops {
		if _, err := sobject.WriteOperation(ctx, targetSO, opData, account_settings.ProcessAccountSettingsOps); err != nil {
			return errors.Wrap(err, "write sync op")
		}
	}
	return nil
}

// buildAccountSettingsSyncOps encodes the changes that bring target to source.
func buildAccountSettingsSyncOps(
	source *account_settings.AccountSettings,
	target *account_settings.AccountSettings,
) ([][]byte, error) {
	// Treat missing settings as empty snapshots.
	if source == nil {
		source = &account_settings.AccountSettings{}
	}
	if target == nil {
		target = &account_settings.AccountSettings{}
	}

	// Emit a changed display name before the keyed settings.
	ops := make([][]byte, 0)
	if source.GetDisplayName() != target.GetDisplayName() {
		opData, err := marshalAccountSettingsSyncOp(&account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_UpdateDisplayName{
				UpdateDisplayName: &account_settings.UpdateDisplayNameOp{
					DisplayName: source.GetDisplayName(),
				},
			},
		})
		if err != nil {
			return nil, err
		}
		ops = append(ops, opData)
	}

	// Emit the ops that bring the paired devices to the source's.
	devOps, err := pairedDeviceSyncOps(source.GetPairedDevices(), target.GetPairedDevices())
	if err != nil {
		return nil, err
	}
	ops = append(ops, devOps...)

	// Emit the ops that bring the entity keypairs to the source's.
	kpOps, err := entityKeypairSyncOps(source.GetEntityKeypairs(), target.GetEntityKeypairs())
	if err != nil {
		return nil, err
	}
	ops = append(ops, kpOps...)

	// Emit the ops that bring the Session presentations to the source's.
	presOps, err := sessionPresentationSyncOps(source.GetSessionPresentations(), target.GetSessionPresentations())
	if err != nil {
		return nil, err
	}
	ops = append(ops, presOps...)

	// The settings never unset the developer Space, so a source without one
	// leaves the target's developer Space alone.
	if id := source.GetDeveloperSpaceId(); id != "" && id != target.GetDeveloperSpaceId() {
		opData, err := marshalAccountSettingsSyncOp(&account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_SetDeveloperSpace{
				SetDeveloperSpace: &account_settings.SetDeveloperSpaceOp{
					SpaceId:         id,
					PreviousSpaceId: target.GetDeveloperSpaceId(),
				},
			},
		})
		if err != nil {
			return nil, err
		}
		ops = append(ops, opData)
	}

	return ops, nil
}

// pairedDeviceSyncOps returns the ops that bring the target's paired devices
// to the source's, keyed by peer identity.
func pairedDeviceSyncOps(source, target []*account_settings.PairedDevice) ([][]byte, error) {
	// Index both lists by peer identity.
	sourceDevices := make(map[string]*account_settings.PairedDevice, len(source))
	targetDevices := make(map[string]*account_settings.PairedDevice, len(target))
	for _, dev := range source {
		sourceDevices[dev.GetPeerId()] = dev
	}
	for _, dev := range target {
		targetDevices[dev.GetPeerId()] = dev
	}

	// Add each source device the target lacks or holds differently.
	var ops [][]byte
	for _, peerID := range sortedStringKeys(sourceDevices) {
		src := sourceDevices[peerID]
		if dst, ok := targetDevices[peerID]; ok && src.EqualVT(dst) {
			continue
		}
		opData, err := marshalAccountSettingsSyncOp(&account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_AddPairedDevice{
				AddPairedDevice: src.CloneVT(),
			},
		})
		if err != nil {
			return nil, err
		}
		ops = append(ops, opData)
	}

	// Remove each target device the source lacks.
	for _, peerID := range sortedStringKeys(targetDevices) {
		if _, ok := sourceDevices[peerID]; ok {
			continue
		}
		opData, err := marshalAccountSettingsSyncOp(&account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_RemovePairedDevice{
				RemovePairedDevice: &account_settings.RemovePairedDeviceOp{
					PeerId: peerID,
				},
			},
		})
		if err != nil {
			return nil, err
		}
		ops = append(ops, opData)
	}
	return ops, nil
}

// entityKeypairSyncOps returns the ops that bring the target's entity keypairs
// to the source's, keyed by peer identity.
func entityKeypairSyncOps(source, target []*session.EntityKeypair) ([][]byte, error) {
	// Index both lists by peer identity.
	sourceKeypairs := make(map[string]*session.EntityKeypair, len(source))
	targetKeypairs := make(map[string]*session.EntityKeypair, len(target))
	for _, kp := range source {
		sourceKeypairs[kp.GetPeerId()] = kp
	}
	for _, kp := range target {
		targetKeypairs[kp.GetPeerId()] = kp
	}

	// Add each source keypair the target lacks or holds differently.
	var ops [][]byte
	for _, peerID := range sortedStringKeys(sourceKeypairs) {
		src := sourceKeypairs[peerID]
		if dst, ok := targetKeypairs[peerID]; ok && src.EqualVT(dst) {
			continue
		}
		opData, err := marshalAccountSettingsSyncOp(&account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_AddEntityKeypair{
				AddEntityKeypair: src.CloneVT(),
			},
		})
		if err != nil {
			return nil, err
		}
		ops = append(ops, opData)
	}

	// Remove each target keypair the source lacks.
	for _, peerID := range sortedStringKeys(targetKeypairs) {
		if _, ok := sourceKeypairs[peerID]; ok {
			continue
		}
		opData, err := marshalAccountSettingsSyncOp(&account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_RemoveEntityKeypair{
				RemoveEntityKeypair: &account_settings.RemoveEntityKeypairOp{
					PeerId: peerID,
				},
			},
		})
		if err != nil {
			return nil, err
		}
		ops = append(ops, opData)
	}
	return ops, nil
}

// sessionPresentationSyncOps returns the ops that bring the target's Session
// presentations to the source's, keyed by peer identity.
func sessionPresentationSyncOps(source, target []*account_settings.SessionPresentation) ([][]byte, error) {
	// Index both lists by peer identity.
	sourcePresentations := make(map[string]*account_settings.SessionPresentation, len(source))
	targetPresentations := make(map[string]*account_settings.SessionPresentation, len(target))
	for _, pres := range source {
		sourcePresentations[pres.GetPeerId()] = pres
	}
	for _, pres := range target {
		targetPresentations[pres.GetPeerId()] = pres
	}

	// Upsert each source presentation the target lacks or holds differently.
	var ops [][]byte
	for _, peerID := range sortedStringKeys(sourcePresentations) {
		src := sourcePresentations[peerID]
		if dst, ok := targetPresentations[peerID]; ok && src.EqualVT(dst) {
			continue
		}
		opData, err := marshalAccountSettingsSyncOp(&account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_UpsertSessionPresentation{
				UpsertSessionPresentation: src.CloneVT(),
			},
		})
		if err != nil {
			return nil, err
		}
		ops = append(ops, opData)
	}

	// Remove each target presentation the source lacks.
	for _, peerID := range sortedStringKeys(targetPresentations) {
		if _, ok := sourcePresentations[peerID]; ok {
			continue
		}
		opData, err := marshalAccountSettingsSyncOp(&account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_RemoveSessionPresentation{
				RemoveSessionPresentation: &account_settings.RemoveSessionPresentationOp{
					PeerId: peerID,
				},
			},
		})
		if err != nil {
			return nil, err
		}
		ops = append(ops, opData)
	}
	return ops, nil
}

func sortedStringKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func marshalAccountSettingsSyncOp(
	op *account_settings.AccountSettingsOp,
) ([]byte, error) {
	data, err := op.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal account settings sync op")
	}
	return data, nil
}
