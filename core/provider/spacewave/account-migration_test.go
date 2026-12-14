package provider_spacewave

import (
	"testing"

	"github.com/s4wave/spacewave/core/provider"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// TestDepartureRequestCarriesPQBundle proves a post-quantum destination
// sends the bundle that resolves its peer ID and signature, and an Ed25519
// destination sends none.
func TestDepartureRequestCarriesPQBundle(t *testing.T) {
	transition := &provider.AccountTransition{OperationId: "op"}

	// A PQ destination names its bundle peer and sends the bundle.
	sigPriv, kemPriv, bundle, pid, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := departureRequest(transition, peer.WrapBundlePrivKey(sigPriv, kemPriv, bundle))
	if err != nil {
		t.Fatal(err)
	}
	req := &api.AccountDepartureRequest{}
	if err := req.UnmarshalVT(body); err != nil {
		t.Fatal(err)
	}
	if req.GetDestinationPeerId() != pid.String() || !pid.MatchesBundle(req.GetDestinationKeyBundle()) {
		t.Fatalf("departure names %s with bundle match %v", req.GetDestinationPeerId(), pid.MatchesBundle(req.GetDestinationKeyBundle()))
	}
	data, err := transition.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	pub, _, err := req.GetDestinationKeyBundle().Verify()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := pub.Verify(append([]byte(accountMigrationDomain), data...), req.GetDestinationSignature()); err != nil || !ok {
		t.Fatalf("bundle key does not verify the receipt: %v", err)
	}

	// An Ed25519 destination sends no bundle.
	edPriv, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err = departureRequest(transition, edPriv)
	if err != nil {
		t.Fatal(err)
	}
	req = &api.AccountDepartureRequest{}
	if err := req.UnmarshalVT(body); err != nil {
		t.Fatal(err)
	}
	if req.GetDestinationKeyBundle().SizeVT() != 0 {
		t.Fatal("Ed25519 departure carries a bundle")
	}
}
