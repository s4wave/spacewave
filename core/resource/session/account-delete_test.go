package resource_session_test

import (
	"context"
	"testing"
	"time"

	"github.com/pkg/errors"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_session "github.com/s4wave/spacewave/core/resource/session"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// failMarkController is a session controller whose SetSessionState fails and
// leaves the sessions ACTIVE.
type failMarkController struct {
	session.SessionController
}

// SetSessionState fails without changing any entry.
func (c *failMarkController) SetSessionState(ctx context.Context, refs []*session.SessionRef, state session.SessionListState) error {
	return errors.New("injected mark failure")
}

// TestDeleteAccountKeepsKeysOfListedSession runs an account delete whose
// session stays ACTIVE, and checks that the delete fails with the session's
// keys and volume kept: an ACTIVE session without its keys would mount under
// a fresh peer key and without its PIN lock.
func TestDeleteAccountKeepsKeysOfListedSession(t *testing.T) {
	// Create a local session and write a key under its prefix.
	ctx := context.Background()
	env := setupTestEnv(ctx, t)
	srcRef, srcIdx := env.createSession(ctx, t)
	srcAcc := env.accessAccount(ctx, t, srcRef)
	provRef := srcRef.GetProviderResourceRef()
	objectStoreID := provider_local.SessionObjectStoreID(provRef.GetProviderId(), provRef.GetProviderAccountId())
	vol := srcAcc.GetVolume()
	key := []byte(provRef.GetId() + "/test-key")
	readKey := func() bool {
		t.Helper()
		handle, _, ref, err := volume.ExBuildObjectStoreAPI(ctx, env.tb.Bus, false, objectStoreID, vol.GetID(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer ref.Release()
		tx, err := handle.GetObjectStore().NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		_, found, err := tx.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	handle, _, ref, err := volume.ExBuildObjectStoreAPI(ctx, env.tb.Bus, false, objectStoreID, vol.GetID(), nil)
	if err != nil {
		t.Fatal(err)
	}
	wtx, err := handle.GetObjectStore().NewTransaction(ctx, true)
	if err != nil {
		ref.Release()
		t.Fatal(err)
	}
	if err := wtx.Set(ctx, key, []byte("secret")); err != nil {
		wtx.Discard()
		ref.Release()
		t.Fatal(err)
	}
	err = wtx.Commit(ctx)
	ref.Release()
	if err != nil {
		t.Fatal(err)
	}

	// Delete the account through a controller that cannot mark the session.
	sessCtrl := &failMarkController{SessionController: env.sessCtrl}
	err = resource_session.DeleteProviderAccount(
		ctx, logrus.NewEntry(logrus.New()), env.tb.Bus, sessCtrl,
		provRef.GetProviderId(), provRef.GetProviderAccountId(), objectStoreID, vol,
	)
	if err == nil {
		t.Fatal("expected the delete to fail while the session stays ACTIVE")
	}

	// The session stays listed and keeps its key.
	entry, err := env.sessCtrl.GetSessionByIdx(ctx, srcIdx)
	if err != nil {
		t.Fatal(err)
	}
	if entry == nil {
		t.Fatal("session unlisted despite the failed delete")
	}
	if entry.GetState() != session.SessionListState_SESSION_LIST_STATE_ACTIVE {
		t.Fatalf("session state %v after the failed mark", entry.GetState())
	}
	if !readKey() {
		t.Fatal("session key wiped while the session is still listed")
	}
}

// hostOwnedVolume is an open volume whose file another process owns, as a
// plugin's volume is on a native device.
type hostOwnedVolume struct {
	volume.Volume
}

// Delete deletes nothing.
func (v *hostOwnedVolume) Delete() error {
	return volume.ErrDeleteThroughStorage
}

// TestDeleteAccountThroughStorage deletes an account whose open volume cannot
// delete itself, and checks that the delete removes the volume through its
// storage and unlists the session.
func TestDeleteAccountThroughStorage(t *testing.T) {
	// Open the account of a local session.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	srcRef, srcIdx := env.createSession(ctx, t)
	srcAcc := env.accessAccount(ctx, t, srcRef)
	provRef := srcRef.GetProviderResourceRef()
	providerID, accountID := provRef.GetProviderId(), provRef.GetProviderAccountId()
	volumeID := provider_local.StorageVolumeID(providerID, accountID)
	if !env.storage.HasVolume(volumeID) {
		t.Fatal("account volume missing after the first open")
	}

	// Delete the account while it is open.
	err := resource_session.DeleteProviderAccount(
		ctx, logrus.NewEntry(logrus.New()), env.tb.Bus, env.sessCtrl,
		providerID, accountID, provider_local.SessionObjectStoreID(providerID, accountID),
		&hostOwnedVolume{Volume: srcAcc.GetVolume()},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Neither the volume nor the session is left.
	if env.storage.HasVolume(volumeID) {
		t.Fatal("account volume present after the delete")
	}
	entry, err := env.sessCtrl.GetSessionByIdx(ctx, srcIdx)
	if err != nil {
		t.Fatal(err)
	}
	if entry != nil {
		t.Fatal("session listed after the delete")
	}
}

// TestResumeAccountDelete stops an account delete once its session is
// DELETING, and checks that nothing opens the account and that the resume
// deletes the volume without opening it and unlists the session.
func TestResumeAccountDelete(t *testing.T) {
	// Create a local session and open its account once, creating the volume.
	ctx := context.Background()
	env := setupTestEnv(ctx, t)
	srcRef, srcIdx := env.createSession(ctx, t)
	provRef := srcRef.GetProviderResourceRef()
	providerID, accountID := provRef.GetProviderId(), provRef.GetProviderAccountId()
	_, accRel, err := env.prov.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		t.Fatal(err)
	}
	accRel()
	volumeID := provider_local.StorageVolumeID(providerID, accountID)
	if !env.storage.HasVolume(volumeID) {
		t.Fatal("account volume missing after the first open")
	}

	// Stop the delete right after the mark: the session is DELETING.
	if err := env.sessCtrl.SetSessionState(ctx, []*session.SessionRef{srcRef}, session.SessionListState_SESSION_LIST_STATE_DELETING); err != nil {
		t.Fatal(err)
	}
	entry, err := env.sessCtrl.GetSessionByIdx(ctx, srcIdx)
	if err != nil {
		t.Fatal(err)
	}
	if entry.GetState() != session.SessionListState_SESSION_LIST_STATE_DELETING {
		t.Fatalf("session state %v after the mark", entry.GetState())
	}

	// Neither a mount nor a direct open of the account opens it.
	if _, _, err := env.prov.AccessProviderAccount(ctx, accountID, nil); !errors.Is(err, session.ErrAccountDeleting) {
		t.Fatalf("account access returned %v, want ErrAccountDeleting", err)
	}
	mountCtx, mountCancel := context.WithTimeout(ctx, 10*time.Second)
	_, mountRef, err := session.ExMountSession(mountCtx, env.tb.Bus, srcRef, false, nil)
	mountCancel()
	if mountRef != nil {
		mountRef.Release()
	}
	if !errors.Is(err, session.ErrAccountDeleting) {
		t.Fatalf("mount returned %v, want ErrAccountDeleting", err)
	}

	// The resume deletes the volume without opening it and unlists the session.
	le := logrus.NewEntry(logrus.New())
	if err := resource_session.ResumeAccountDelete(ctx, le, env.tb.Bus, srcRef); err != nil {
		t.Fatal(err)
	}
	if env.storage.HasVolume(volumeID) {
		t.Fatal("account volume present after the resume")
	}
	entry, err = env.sessCtrl.GetSessionByIdx(ctx, srcIdx)
	if err != nil {
		t.Fatal(err)
	}
	if entry != nil {
		t.Fatal("session still listed after the resume")
	}

	// A second resume finds nothing to do.
	if err := resource_session.ResumeAccountDelete(ctx, le, env.tb.Bus, srcRef); err != nil {
		t.Fatal(err)
	}
	if env.storage.HasVolume(volumeID) {
		t.Fatal("account volume recreated by a second resume")
	}
}

// TestResumeAccountDeleteStopsRunningTracker holds a reference to the account
// across its whole delete, so its tracker runs through it. The delete must
// make that tracker refuse before the entry goes: otherwise a later rerun,
// such as the cloud's account deleted event, opens the volume again, and an
// access hands back the account over the deleted volume.
func TestResumeAccountDeleteStopsRunningTracker(t *testing.T) {
	// Open the account and keep the reference.
	ctx := context.Background()
	env := setupTestEnv(ctx, t)
	srcRef, _ := env.createSession(ctx, t)
	provRef := srcRef.GetProviderResourceRef()
	providerID, accountID := provRef.GetProviderId(), provRef.GetProviderAccountId()
	_, accRel, err := env.prov.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer accRel()
	volumeID := provider_local.StorageVolumeID(providerID, accountID)

	// Mark the account and resume its delete while the reference is held.
	if err := env.sessCtrl.SetSessionState(ctx, []*session.SessionRef{srcRef}, session.SessionListState_SESSION_LIST_STATE_DELETING); err != nil {
		t.Fatal(err)
	}
	le := logrus.NewEntry(logrus.New())
	if err := resource_session.ResumeAccountDelete(ctx, le, env.tb.Bus, srcRef); err != nil {
		t.Fatal(err)
	}
	if env.storage.HasVolume(volumeID) {
		t.Fatal("account volume present after the resume")
	}

	// An access after the delete gets no account over the deleted volume:
	// the tracker refused during the delete, so the access reruns it, and
	// the rerun finds the account's key gone.
	actx, acancel := context.WithTimeout(ctx, 10*time.Second)
	defer acancel()
	_, rel, err := env.prov.AccessProviderAccount(actx, accountID, nil)
	if err == nil {
		rel()
		t.Fatal("access after the delete returned the account its delete removed")
	}
	if errors.Is(err, session.ErrAccountDeleting) || actx.Err() != nil {
		t.Fatalf("access after the delete returned %v, want the tracker to rerun", err)
	}
}
