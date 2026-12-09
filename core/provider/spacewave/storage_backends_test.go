package provider_spacewave_test

import (
	"testing"

	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/provider/accountsettings"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	provider_storage "github.com/s4wave/spacewave/core/provider/storage"
)

// TestCloudProviderStorageAndCapabilityParity verifies that a Spacewave Cloud
// ProviderAccount implements the shared storage-backend, account-settings, and
// capability interfaces and reports its hosted capability flags.
func TestCloudProviderStorageAndCapabilityParity(t *testing.T) {
	// Verify compile-time interface parity with provider_local.ProviderAccount.
	var acc *provider_spacewave.ProviderAccount
	var _ provider_storage.BackendProvider = acc
	var _ accountsettings.StoreProvider = acc
	var _ provider.CapabilitiesProvider = acc

	// Verify reported hosted capability flags on a cloud account.
	caps := acc.GetProviderCapabilities()
	if !caps.GetHasHostedBilling() ||
		!caps.GetHasOrganizations() ||
		!caps.GetHasEmailAuth() ||
		!caps.GetHasHostedRelay() ||
		!caps.GetHasPublicReadHosting() {
		t.Fatalf("expected all hosted capabilities true on cloud account, got %+v", caps)
	}
}
