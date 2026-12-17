//go:build !js

package spacewave_cli

import (
	"testing"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
)

// TestDeviceBridgeCommandAndPresets verifies the `spacewave device bridge`
// subcommands, flags, and ergonomic preset expansion.
func TestDeviceBridgeCommandAndPresets(t *testing.T) {
	// Verify subcommands and flags are registered under `spacewave device bridge`.
	deviceCmd := newDeviceCommand(nil)
	bridgeCmd := findTestSubcommand(t, deviceCmd, "bridge")
	grantCmd := findTestSubcommand(t, bridgeCmd, "grant")
	revokeCmd := findTestSubcommand(t, bridgeCmd, "revoke")
	listCmd := findTestSubcommand(t, bridgeCmd, "list")
	assertCommandFlags(t, grantCmd, "state-path", "socket-path", "session-index", "target-session-index", "from", "to", "plugin", "target-plugin", "grant-id", "preset", "providers", "world-types", "projections", "mail-classes")
	assertCommandFlags(t, revokeCmd, "state-path", "socket-path", "session-index", "target-session-index", "grant-id", "plugin")
	assertCommandFlags(t, listCmd, "state-path", "socket-path", "output")

	// Expand the liaison preset with borrowed providers.
	src := &device_policy.SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "cjs"}
	dst := &device_policy.SpaceAddress{ProviderId: "spacewave", AccountId: "acct-1", SpaceId: "aperture"}
	liaison, err := BuildCrossSpaceGrant(CrossSpaceGrantSpec{
		Source:    src,
		Target:    dst,
		Preset:    bridgePresetLiaison,
		Providers: []string{"claude-code/default,openai-codex/codex-sol"},
	})
	if err != nil {
		t.Fatalf("BuildCrossSpaceGrant(liaison): %v", err)
	}
	if liaison.GetGrantId() != "cjs-to-aperture-glados-core" {
		t.Fatalf("grant id = %q, want cjs-to-aperture-glados-core", liaison.GetGrantId())
	}
	if !device_policy.CrossSpaceGrantCoversWorldRead(liaison, &device_policy.WorldReadScope{TypeId: "glados/goal"}) {
		t.Fatal("liaison preset must admit glados/goal")
	}
	if !device_policy.CrossSpaceGrantCoversServiceCall(liaison, "glados-core", gladosRemoteProviderProxyServiceID, []*device_policy.ScopeParam{{Key: "provider", Value: "claude-code/default"}}) {
		t.Fatal("liaison preset with --providers must admit claude-code/default")
	}
	if !device_policy.CrossSpaceGrantCoversServiceCall(liaison, "glados-core", gladosTurnTimingProjectionServiceID, nil) {
		t.Fatal("liaison preset must admit turn-timing projection")
	}
	if !device_policy.CrossSpaceGrantCoversServiceCall(liaison, "glados-core", gladosCrossSpaceMailServiceID, []*device_policy.ScopeParam{{Key: "mail_class", Value: "FOCUS_FLOW"}}) {
		t.Fatal("liaison preset must admit FOCUS_FLOW mail class")
	}
	if device_policy.CrossSpaceGrantCoversServiceCall(liaison, "glados-core", gladosCrossSpaceMailServiceID, []*device_policy.ScopeParam{{Key: "mail_class", Value: "TEXT"}}) {
		t.Fatal("liaison preset must not admit free-text TEXT mail class")
	}

	// Expand the trusted-team preset and verify TEXT mail class is included.
	team, err := BuildCrossSpaceGrant(CrossSpaceGrantSpec{
		Source:      src,
		Target:      dst,
		Preset:      bridgePresetTrustedTeam,
		WorldTypes:  []string{"glados/custom:team/"},
		Projections: []string{"turn-timing"},
	})
	if err != nil {
		t.Fatalf("BuildCrossSpaceGrant(trusted-team): %v", err)
	}
	if !device_policy.CrossSpaceGrantCoversServiceCall(team, "glados-core", gladosCrossSpaceMailServiceID, []*device_policy.ScopeParam{{Key: "mail_class", Value: "TEXT"}}) {
		t.Fatal("trusted-team preset must admit TEXT mail class")
	}
	if !device_policy.CrossSpaceGrantCoversWorldRead(team, &device_policy.WorldReadScope{TypeId: "glados/custom", KeyPrefix: "team/1"}) {
		t.Fatal("explicit --world-types prefix scope must be included")
	}
}
