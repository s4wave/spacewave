package provider

import (
	"strings"
	"testing"

	"github.com/s4wave/spacewave/net/peer"
)

// TestAccountTransitionValidateKeyBundles checks that Validate accepts a
// session key bundle naming an authorized Session peer and refuses a bundle
// with a broken signature, a bundle of an unnamed peer, and a repeated bundle.
func TestAccountTransitionValidateKeyBundles(t *testing.T) {
	_, _, bundle, pid, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, other, _, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	broken := bundle.CloneVT()
	broken.BundleSignature[0] ^= 0xff
	mk := func(bundles ...*peer.PeerKeyBundle) *AccountTransition {
		return &AccountTransition{
			OperationId:        "op",
			Source:             &ProviderResourceRef{ProviderId: "local", ProviderAccountId: "src", Id: "settings-src"},
			Destination:        &ProviderResourceRef{ProviderId: "spacewave", ProviderAccountId: "dst", Id: "settings-dst"},
			SessionPeerIds:     []string{pid.String()},
			DestinationPeerIds: []string{pid.String()},
			SessionKeyBundles:  bundles,
		}
	}
	if err := mk(bundle).Validate(); err != nil {
		t.Fatalf("valid bundle: %v", err)
	}
	for name, c := range map[string]struct {
		tr   *AccountTransition
		want string
	}{
		"broken signature": {mk(broken), "account transition session key bundle"},
		"unnamed peer":     {mk(other), "is not in session_peer_ids"},
		"repeated bundle":  {mk(bundle, bundle), "repeats a Session key bundle"},
	} {
		if err := c.tr.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
