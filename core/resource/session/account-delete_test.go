package resource_session_test

import (
	"context"
	"testing"

	"github.com/pkg/errors"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_session "github.com/s4wave/spacewave/core/resource/session"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// failDeleteController is a session controller whose DeleteSession fails and
// leaves the session listed.
type failDeleteController struct {
	session.SessionController
}

// DeleteSession fails without unlisting the session.
func (c *failDeleteController) DeleteSession(ctx context.Context, ref *session.SessionRef) error {
	return errors.New("injected delete failure")
}

// TestDeleteAccountKeepsKeysOfListedSession runs an account delete whose
// session stays listed, and checks that the delete fails with the session's
// keys still on the volume: a listed session without its keys would mount
// under a fresh peer key and without its PIN lock.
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

	// Delete the account through a controller that cannot unlist the session.
	sessCtrl := &failDeleteController{SessionController: env.sessCtrl}
	err = resource_session.DeleteProviderAccount(
		ctx, logrus.NewEntry(logrus.New()), env.tb.Bus, sessCtrl,
		provRef.GetProviderId(), provRef.GetProviderAccountId(), objectStoreID, vol,
	)
	if err == nil {
		t.Fatal("expected the delete to fail while the session stays listed")
	}

	// The session stays listed and keeps its key.
	entry, err := env.sessCtrl.GetSessionByIdx(ctx, srcIdx)
	if err != nil {
		t.Fatal(err)
	}
	if entry == nil {
		t.Fatal("session unlisted despite the failed delete")
	}
	if !readKey() {
		t.Fatal("session key wiped while the session is still listed")
	}
}
