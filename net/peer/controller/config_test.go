package peer_controller

import (
	"testing"

	"github.com/s4wave/spacewave/net/peer"
)

// TestEqualsConfigWithoutPrivKey checks that configs naming different peers
// differ when either one has no private key.
func TestEqualsConfigWithoutPrivKey(t *testing.T) {
	// Name three peers, one by its private key.
	var ids [2]string
	for i := range ids {
		p, err := peer.NewPeer(nil)
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = p.GetPeerID().String()
	}
	_, priv, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	withKey, err := NewConfigWithPrivKey(priv)
	if err != nil {
		t.Fatal(err)
	}

	// Compare them.
	first, second := &Config{PeerId: ids[0]}, &Config{PeerId: ids[1]}
	if first.EqualsConfig(second) {
		t.Error("configs for two peer IDs are equal")
	}
	if !first.EqualsConfig(&Config{PeerId: ids[0]}) {
		t.Error("configs for one peer ID differ")
	}
	if withKey.EqualsConfig(first) || first.EqualsConfig(withKey) {
		t.Error("a config with a private key equals one without")
	}
	if !withKey.EqualsConfig(withKey.CloneVT()) {
		t.Error("configs for one private key differ")
	}
}
