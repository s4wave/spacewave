//go:build !js

package spacewave_cli

import (
	"math"
	"strings"
	"testing"

	"github.com/aperturerobotics/cli"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
)

// TestDevicePolicyCommandExposesSubcommandsAndFlags checks the policy allow-list commands.
func TestDevicePolicyCommandExposesSubcommandsAndFlags(t *testing.T) {
	// Locate every device policy subcommand.
	deviceCmd := newDeviceCommand(nil)
	approveCmd := findTestSubcommand(t, deviceCmd, "approve")
	policyCmd := findTestSubcommand(t, deviceCmd, "policy")

	// Locate the node-type subcommands.
	nodeTypeCmd := findTestSubcommand(t, policyCmd, "node-type")
	nodeTypeAddCmd := findTestSubcommand(t, nodeTypeCmd, "add")
	nodeTypeRemoveCmd := findTestSubcommand(t, nodeTypeCmd, "remove")

	// Check the flags of each located subcommand.
	assertCommandFlags(t, approveCmd, "state-path", "socket-path", "session-index", "space", "ticket")
	assertCommandFlags(t, findTestSubcommand(t, deviceCmd, "show"), "state-path", "socket-path", "session-index", "space", "output")
	assertCommandFlags(t, nodeTypeAddCmd, "state-path", "socket-path")
	assertCommandFlags(t, nodeTypeRemoveCmd, "state-path", "socket-path")

	// Check the launch approval subcommands.
	launchCmd := findTestSubcommand(t, policyCmd, "launch")
	assertCommandFlags(t, findTestSubcommand(t, launchCmd, "approve"), "state-path", "socket-path", "session-index", "space", "host-execution", "allow-child-model", "allow-secret-plugin", "allow-session-gateway-plugin", "allow-image-signer")
	assertCommandFlags(t, findTestSubcommand(t, launchCmd, "revoke"), "state-path", "socket-path", "session-index", "space")

	// Check the background fill policy subcommand and flags.
	fillCmd := findTestSubcommand(t, policyCmd, "fill")
	fillSetCmd := findTestSubcommand(t, fillCmd, "set")
	assertCommandFlags(t, fillSetCmd, "state-path", "socket-path", "enabled", "max-queue-depth")

	// Reject missing flags and uint32 overflow upfront before connecting to any daemon.
	app := &cli.App{Commands: []*cli.Command{deviceCmd}}
	if err := app.Run([]string{"spacewave", "device", "policy", "fill", "set"}); err == nil || !strings.Contains(err.Error(), "--enabled") {
		t.Fatalf("missing flags error = %v, want --enabled/--max-queue-depth prompt", err)
	}
	if uint64(math.MaxUint) > math.MaxUint32 {
		if err := app.Run([]string{"spacewave", "device", "policy", "fill", "set", "--max-queue-depth", "5000000000"}); err == nil || !strings.Contains(err.Error(), "uint32") {
			t.Fatalf("overflow max-queue-depth error = %v, want uint32 range rejection", err)
		}
	}

	// Verify partial fill mutations preserve untouched fields and support reset to 0.
	policy := &device_policy.DevicePolicy{}
	applyFillPolicyMutation(policy, true, true, true, 4)
	if !policy.FillEnabled() || policy.EffectiveMaxFillQueueDepth() != 4 {
		t.Fatalf("after initial fill set = %+v", policy.GetFillPolicy())
	}
	applyFillPolicyMutation(policy, true, false, false, 0)
	if policy.FillEnabled() || policy.GetFillPolicy().GetMaxFillQueueDepth() != 4 {
		t.Fatalf("disabling fill should keep max queue depth = %+v", policy.GetFillPolicy())
	}
	applyFillPolicyMutation(policy, false, false, true, 0)
	if policy.EffectiveMaxFillQueueDepth() != device_policy.DefaultMaxFillQueueDepth {
		t.Fatalf("resetting max queue depth to 0 should restore default = %+v", policy.GetFillPolicy())
	}
}

// findTestSubcommand returns the requested command or fails the test.
func findTestSubcommand(t *testing.T, cmd *cli.Command, name string) *cli.Command {
	// Find the requested command.
	t.Helper()
	for _, sub := range cmd.Subcommands {
		if sub.Name == name {
			return sub
		}
	}

	// Report a missing command.
	t.Fatalf("subcommand %q missing from %s", name, cmd.Name)
	return nil
}
