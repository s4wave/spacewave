package sobject_invite

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

func TestBuildJoinResponse(t *testing.T) {
	ctx := context.Background()
	p, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := p.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := BuildJoinResponse("inv-123", "", priv)
	if err != nil {
		t.Fatalf("BuildJoinResponse: %v", err)
	}

	if resp.GetInviteId() != "inv-123" {
		t.Fatal("invite_id mismatch")
	}
	if resp.GetResponderPeerId() != p.GetPeerID().String() {
		t.Fatal("responder_peer_id mismatch")
	}
	if len(resp.GetResponderPubkey()) == 0 {
		t.Fatal("responder_pubkey should not be empty")
	}
	if resp.GetSignature().SizeVT() == 0 {
		t.Fatal("signature should not be nil")
	}

	// Verify the signature is valid.
	pubKey := priv.GetPublic()
	signData, err := (&sobject.SOJoinResponse{
		InviteId:        resp.GetInviteId(),
		ResponderPeerId: resp.GetResponderPeerId(),
		ResponderPubkey: resp.GetResponderPubkey(),
	}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	valid, err := resp.GetSignature().VerifyWithPublic("sobject join response", pubKey, signData)
	if err != nil {
		t.Fatal(err)
	}
	if !valid {
		t.Fatal("signature should be valid")
	}
}

func TestBuildJoinResponseSignatureContext(t *testing.T) {
	ctx := context.Background()
	p, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := p.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := BuildJoinResponse("inv-456", "", priv)
	if err != nil {
		t.Fatal(err)
	}

	// Wrong signing context should fail verification.
	signData, err := (&sobject.SOJoinResponse{
		InviteId:        resp.GetInviteId(),
		ResponderPeerId: resp.GetResponderPeerId(),
		ResponderPubkey: resp.GetResponderPubkey(),
	}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	valid, err := resp.GetSignature().VerifyWithPublic("wrong context", priv.GetPublic(), signData)
	if err != nil {
		t.Fatal(err)
	}
	if valid {
		t.Fatal("signature should not validate with wrong context")
	}
}

// TestValidateRedeemerAccountClaim proves that the account a redeemer claims
// is signed by both of its peers: the redeemer carries the claim they agree
// on, and a mismatch or an account rewritten after signing is refused.
func TestValidateRedeemerAccountClaim(t *testing.T) {
	ctx := context.Background()
	keys := make([]crypto.PrivKey, 2)
	for i := range keys {
		p, err := peer.NewPeer(nil)
		if err != nil {
			t.Fatal(err)
		}
		if keys[i], err = p.GetPrivKey(ctx); err != nil {
			t.Fatal(err)
		}
	}
	build := func(key crypto.PrivKey, accountID string) *sobject.SOJoinResponse {
		resp, err := BuildJoinResponse("inv-1", accountID, key)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Both peers claim the same account.
	r, err := ValidateRedeemer(build(keys[0], "acct-a"), build(keys[1], "acct-a"))
	if err != nil {
		t.Fatal(err)
	}
	claim := r.AccountClaim()
	if claim.GetAccountId() != "acct-a" || claim.GetStoragePeerId() != r.StoragePeerID.String() {
		t.Fatalf("claim %v", claim)
	}

	// The peers claim different accounts.
	if _, err := ValidateRedeemer(build(keys[0], "acct-a"), build(keys[1], "acct-b")); err == nil {
		t.Fatal("accepted peers claiming different accounts")
	}

	// A relay rewrites both claims after signing.
	session, storage := build(keys[0], "acct-a"), build(keys[1], "acct-a")
	session.AccountId, storage.AccountId = "acct-v", "acct-v"
	if _, err := ValidateRedeemer(session, storage); err == nil {
		t.Fatal("accepted a claim rewritten after signing")
	}
}
