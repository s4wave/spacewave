package provider_spacewave

import (
	"testing"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
)

// TestValidateTargetedMailboxProofRequiresEnvelopeForTargetedInvite proves a
// targeted invite needs the owner-signed envelope.
func TestValidateTargetedMailboxProofRequiresEnvelopeForTargetedInvite(t *testing.T) {
	err := validateTargetedMailboxProof(
		&api.MailboxEntry{AccountId: "acct-target"},
		&sobject.SOInvite{InviteId: "inv-1", TargetAccountId: "acct-target"},
		nil,
		"space-1",
		"acct-owner",
	)
	if err == nil {
		t.Fatalf("expected missing targeted proof to fail")
	}
}
