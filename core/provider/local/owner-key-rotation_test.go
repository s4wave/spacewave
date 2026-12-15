//go:build !js && !tinygo

package provider_local_test

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
)

// TestOwnerRotatesLocalSpaceKey checks that the owner of a local Space rotates
// its key through the SharedObject, granting the next epoch to every reader
// with a current grant and keeping the prior epoch.
func TestOwnerRotatesLocalSpaceKey(t *testing.T) {
	// Start the owner account and a member account.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, owner, _, releaseOwner := setupProviderAndSession(ctx, t)
	defer releaseOwner()
	_, _, _, memberSess, releaseMember := setupProviderAndSession(ctx, t)
	defer releaseMember()

	// Create and mount a Space owned by the owner account.
	spaceRef, err := owner.CreateSharedObject(ctx, "rotate-key-space", &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spaceSO, relSpace, err := owner.MountSharedObject(ctx, spaceRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relSpace()

	// Add the member as a reader and record the state before rotation.
	host := spaceSO.(sobject.InviteHost)
	addReader(ctx, t, spaceSO, host, memberSess)
	before, err := host.GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// The owner rotates the Space key through the SharedObject.
	rotator, ok := spaceSO.(sobject.KeyEpochRotator)
	if !ok {
		t.Fatal("local Space does not rotate its key")
	}
	epoch, err := rotator.RotateKeyEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prior := before.CurrentKeyEpoch().GetEpoch()
	if epoch.GetEpoch() != prior+1 {
		t.Fatalf("rotated to epoch %d after %d", epoch.GetEpoch(), prior)
	}

	// The stored epoch grants the owner and the member a current key.
	after, err := host.GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.CurrentKeyEpoch().GetEpoch() != epoch.GetEpoch() {
		t.Fatalf("stored current epoch %d, want %d", after.CurrentKeyEpoch().GetEpoch(), epoch.GetEpoch())
	}
	ownerInner, legacy, err := after.CurrentKeyEpoch().FindGrant(spaceSO.GetPeerID().String()).OpenInnerData(host.GetPrivKey(), nil, spaceSO.GetSharedObjectID())
	if err != nil || legacy {
		t.Fatalf("owner grant: legacy=%v, err=%v", legacy, err)
	}
	memberGrant := after.CurrentKeyEpoch().FindGrant(memberSess.GetPeerId().String())
	memberInner, legacy, err := memberGrant.OpenInnerData(memberSess.GetPrivKey(), memberSess.GetKemPrivKey(), spaceSO.GetSharedObjectID())
	if err != nil || legacy || !memberInner.EqualVT(ownerInner) {
		t.Fatalf("member grant: legacy=%v, err=%v", legacy, err)
	}

	// The prior epoch stays with its grants.
	if !after.GetKeyEpoch(prior).EqualVT(before.CurrentKeyEpoch()) {
		t.Fatal("rotation changed the prior key epoch")
	}
}
