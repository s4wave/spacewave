package provider_spacewave

import (
	"context"
	"os"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/sirupsen/logrus"
)

// deleteProofTimeout bounds the metadata read that proves a delete notice.
const deleteProofTimeout = 30 * time.Second

// deletedSOCacheKept reports the switch for a deleted shared object's
// verified cache: when the environment variable SPACEWAVE_DELETED_SO_CACHE is
// "keep", a deleted object keeps its verified cache, with any work pending
// publication, and a delete notice applies without proof, as before the cache
// was dropped. It is read on each use, so changing it takes a restart.
func deletedSOCacheKept() bool { return os.Getenv("SPACEWAVE_DELETED_SO_CACHE") == "keep" }

// handleAccountSONotify applies an account-level shared object notify. A
// delete drops the object once the cloud proves the deletion, metadata patches
// the cached metadata, and an access change refetches the shared object list.
// Other notifies refetch the list only when the object is unknown. A delete
// makes one cloud call, so the caller runs it off any event loop. A config
// change wakes a mount that waits to be admitted.
func (a *ProviderAccount) handleAccountSONotify(
	ctx context.Context,
	soID string,
	payload *api.SONotifyEventPayload,
) {
	// A notify without an object has nothing to apply.
	if soID == "" {
		return
	}

	// A deleted object leaves the account entirely, with its pending work,
	// only once the cloud proves it gone. Otherwise the cloud list decides.
	if payload.GetChangeType() == "delete" {
		le := a.le.WithField("sobject-id", soID)
		if deletedSOCacheKept() || a.sharedObjectDeletionProven(ctx, soID, le) {
			a.forgetDeletedSharedObject(ctx, soID, le)
			return
		}
		le.Warn("delete notify for a shared object the cloud did not prove deleted: keeping it")
		a.invalidateSharedObjectList()
		return
	}

	// A new config may admit a Session whose mount waits for a credential.
	if payload.GetChangeType() == "configChanged" {
		if tkr, ok := a.sobjects.GetKey(soID); ok {
			tkr.configMayHaveChanged()
		}
	}

	// Patch cached metadata in place.
	if payload.GetChangeType() == "metadata" && payload.GetMetadata().SizeVT() != 0 {
		a.SetSharedObjectMetadata(soID, payload.GetMetadata())
		a.PatchSharedObjectListMetadata(soID, payload.GetMetadata())
	}

	// The cloud list now decides membership, even for an object this account
	// created.
	if payload.GetChangeType() == "access_changed" {
		a.invalidateSharedObjectLookup()
		a.settleCreatedSharedObjectListEntry(soID)
		a.le.WithField("sobject-id", soID).Debug("invalidating shared object list after access change")
		a.invalidateSharedObjectList()
		return
	}

	// Refetch the list for an object the account does not know yet.
	if a.HasCachedSharedObject(soID) {
		return
	}
	a.le.WithField("sobject-id", soID).Debug("invalidating shared object list after so notify for unknown so")
	a.invalidateSharedObjectList()
}

// sharedObjectDeletionProven reports whether the cloud proves soID deleted: a
// fresh metadata read refused with rbac_denied, which the cloud answers for an
// object it no longer has, or resource_not_found. Any other answer, a read
// that succeeds, an access gate, or a failed or timed out read, does not prove
// it, so the caller keeps the object's pending work. A reader whose access
// was revoked gets the same refusal, and the cloud no longer accepts its work.
func (a *ProviderAccount) sharedObjectDeletionProven(ctx context.Context, soID string, le *logrus.Entry) bool {
	// Without a Session there is no proof.
	if a.sessionClient == nil {
		return false
	}

	// Read the object's metadata, bounded so a stalled cloud keeps the work.
	ctx, cancel := context.WithTimeout(ctx, deleteProofTimeout)
	defer cancel()
	_, err := a.sessionClient.GetSOMetadata(ctx, soID)

	// Only the refusal the cloud answers for a deleted object proves it.
	var ce *clouderror.Error
	if errors.As(err, &ce) && (ce.Code == "rbac_denied" || ce.Code == "resource_not_found") {
		return true
	}
	if err != nil {
		le.WithError(err).Debug("delete notify: metadata read did not prove the deletion")
	}
	return false
}
