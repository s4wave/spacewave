package resource_account_test

import (
	"strings"
	"testing"

	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	resource_account "github.com/s4wave/spacewave/core/resource/account"
	s4wave_account "github.com/s4wave/spacewave/sdk/account"
)

func TestRevokeSessionRejectsPathTraversalPeerID(t *testing.T) {
	acc := &provider_spacewave.ProviderAccount{}
	res := resource_account.NewAccountResource(acc)
	if res == nil {
		t.Fatal("NewAccountResource returned nil")
	}
	defer res.Release()

	for _, bad := range []string{"", ".", "..", "../../other/endpoint", "a/b"} {
		_, err := res.RevokeSession(t.Context(), &s4wave_account.RevokeSessionRequest{
			SessionPeerId: bad,
		})
		if err == nil || !strings.Contains(err.Error(), "session_peer_id") {
			t.Fatalf("RevokeSession(%q) err = %v, want session_peer_id validation error", bad, err)
		}
	}
}
