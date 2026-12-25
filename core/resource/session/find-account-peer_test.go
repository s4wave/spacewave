package resource_session

import (
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
)

// TestFindAccountPeer checks that only a peer that joined for the account counts
// as the account's own.
func TestFindAccountPeer(t *testing.T) {
	cfg := &sobject.SharedObjectConfig{Participants: []*sobject.SOParticipantConfig{
		{PeerId: "device", EntityId: "account"},
		{PeerId: "member", EntityId: "other"},
		{PeerId: "unknown"},
	}}
	for _, test := range []struct {
		peerID, accountID string
		participates, own bool
	}{
		{peerID: "device", accountID: "account", participates: true, own: true},
		{peerID: "member", accountID: "account", participates: true},
		{peerID: "unknown", accountID: "account", participates: true},
		{peerID: "unknown", participates: true},
		{peerID: "absent", accountID: "account"},
	} {
		participates, own := findAccountPeer(cfg, test.peerID, test.accountID)
		if participates != test.participates || own != test.own {
			t.Errorf("findAccountPeer(%q, %q) = %v, %v", test.peerID, test.accountID, participates, own)
		}
	}
}
