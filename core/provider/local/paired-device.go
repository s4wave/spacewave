package provider_local

import (
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
)

// RecordPairedDevice persists a verified Device identity in account settings.
// SpaceLink approval uses it so the originating account restores P2P sync after
// daemon restart without repeating enrollment. Approving a Device again keeps
// the storage peers recorded for it.
func (a *ProviderAccount) RecordPairedDevice(
	ctx context.Context,
	remotePeerID string,
	displayName string,
) error {
	// Parse the peer ID and mark it pending enrollment.
	if remotePeerID == "" {
		return errors.New("paired Device peer ID is required")
	}
	pendingPeerID, err := peer.ParsePeerID(remotePeerID)
	if err != nil {
		return errors.Wrap(err, "parse paired Device peer id")
	}
	a.markP2PPendingEnrollPeer(pendingPeerID)

	// Keep the storage peers of an earlier approval, which may still have
	// access. The lock orders this with the admission that records them.
	releaseAuth, err := a.replicaAuth.Lock(ctx)
	if err != nil {
		return err
	}
	defer releaseAuth()
	settings, err := a.readAccountSettings(ctx)
	if err != nil {
		return err
	}
	storagePeerIDs := findPairedDevice(settings, remotePeerID).GetStoragePeerIds()

	// Mount the settings object and queue the paired-device operations.
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return errors.Wrap(err, "get account settings ref")
	}
	so, release, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return errors.Wrap(err, "mount account settings")
	}
	defer release()
	return a.queueAddPairedDevice(ctx, so, remotePeerID, displayName, storagePeerIDs)
}

// findPairedDevice returns the approved Device with the session peer ID, or
// nil.
func findPairedDevice(settings *account_settings.AccountSettings, sessionPeerID string) *account_settings.PairedDevice {
	for _, device := range settings.GetPairedDevices() {
		if device.GetPeerId() == sessionPeerID {
			return device
		}
	}
	return nil
}

// recordedStoragePeers maps every session peer the settings hold to the storage
// peers recorded for it. The map is never nil.
func recordedStoragePeers(settings *account_settings.AccountSettings) map[string][]string {
	// Collect the approved Devices.
	recorded := make(map[string][]string)
	for _, device := range settings.GetPairedDevices() {
		recorded[device.GetPeerId()] = slices.Clone(device.GetStoragePeerIds())
	}

	// Collect the Sessions, also revoked ones, which may still participate.
	for _, session := range settings.GetSessions() {
		if id := session.GetStoragePeerId(); id != "" {
			recorded[session.GetPeerId()] = append(recorded[session.GetPeerId()], id)
		}
	}
	return recorded
}

// recordDeviceStoragePeer records in the account settings that storagePeerID
// writes for the approved Device of sessionPeerID. It does nothing when no such
// Device is approved. The caller holds replicaAuth.
func (a *ProviderAccount) recordDeviceStoragePeer(ctx context.Context, sessionPeerID, storagePeerID string) error {
	// Skip a peer that is recorded, or that joins for no approved Device.
	settings, err := a.readAccountSettings(ctx)
	if err != nil {
		return err
	}
	device := findPairedDevice(settings, sessionPeerID)
	if device == nil || slices.Contains(device.GetStoragePeerIds(), storagePeerID) {
		return nil
	}

	// Replace the Device's entry with one that lists the peer.
	next := device.CloneVT()
	next.StoragePeerIds = append(next.StoragePeerIds, storagePeerID)
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return err
	}
	so, release, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return err
	}
	defer release()
	return commitAccountSettingsOp(ctx, so, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_AddPairedDevice{AddPairedDevice: next},
	})
}

// queueAddPairedDevice queues an AddPairedDevice operation on the given
// (already-mounted) shared object.
func (a *ProviderAccount) queueAddPairedDevice(
	ctx context.Context,
	so sobject.SharedObject,
	remotePeerIDStr string,
	displayName string,
	storagePeerIDs []string,
) error {
	// Normalize the paired-device display name.
	if displayName == "" {
		displayName = "Device"
	}

	// Build and marshal the paired-device operation.
	addOp := &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_AddPairedDevice{
			AddPairedDevice: &account_settings.PairedDevice{
				PeerId:      remotePeerIDStr,
				DisplayName: displayName,
				PairedAt:    time.Now().Unix(),

				StoragePeerIds: storagePeerIDs,
			},
		},
	}
	opData, err := addOp.MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal add paired device op")
	}

	// Queue the paired-device operation.
	if _, _, err := so.QueueOperation(ctx, opData); err != nil {
		return errors.Wrap(err, "queue add paired device operation")
	}

	// Build and queue the session-presentation operation.
	presOp := &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_UpsertSessionPresentation{
			UpsertSessionPresentation: &account_settings.SessionPresentation{
				PeerId:     remotePeerIDStr,
				Label:      displayName,
				DeviceType: "linked",
				ClientName: "Linked device",
			},
		},
	}
	presData, err := presOp.MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal session presentation op")
	}
	if _, _, err := so.QueueOperation(ctx, presData); err != nil {
		return errors.Wrap(err, "queue session presentation operation")
	}
	return nil
}
