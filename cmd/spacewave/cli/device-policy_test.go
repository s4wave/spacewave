//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"math"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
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
	showLaunchCmd := findTestSubcommand(t, launchCmd, "show")
	assertCommandFlags(t, showLaunchCmd, "state-path", "socket-path", "session-index", "space", "json")
	if len(showLaunchCmd.Aliases) == 0 || showLaunchCmd.Aliases[0] != "list" {
		t.Fatalf("launch show aliases = %v, want [list]", showLaunchCmd.Aliases)
	}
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

// TestDevicePolicyLaunchShowFormatsTextAndJSON verifies launch show/list output
// in text and JSON modes, both unfiltered and filtered by --space.
func TestDevicePolicyLaunchShowFormatsTextAndJSON(t *testing.T) {
	// Write a policy file with two Space launch approvals.
	stateDir := t.TempDir()
	policy := &device_policy.DevicePolicy{
		Revision: 1,
		LaunchApproval: []*device_policy.LaunchApproval{
			{
				SpaceId:            "space-a",
				HostExecution:      true,
				AllowedChildModels: []string{"model-1", "model-2"},
				SecretPluginIds:    []string{"glados-core"},
			},
			{
				SpaceId:                 "space-b",
				HostExecution:           false,
				SessionGatewayPluginIds: []string{"glados-matrix"},
				ImageSignerIds:          []string{"12D3KooWGVhTGboSk5zPHWcnuw66ysJ29F8r9RYu75qUTxZ83JL8", "12D3KooWJMSrvzA2vZejumpT7o5QZ8BMK4Yb5GYfqiQgXh6d7GoK"},
			},
		},
	}
	if err := device_policy.WriteFile(stateDir, policy); err != nil {
		t.Fatal(err)
	}

	// Run launch show in text mode and verify columns and values.
	var textBuf bytes.Buffer
	app := &cli.App{
		Writer:   &textBuf,
		Commands: []*cli.Command{newDeviceCommand(nil)},
	}
	if err := app.Run([]string{"spacewave", "device", "policy", "launch", "show", "--state-path", stateDir}); err != nil {
		t.Fatal(err)
	}
	textOut := textBuf.String()
	var rows [][]string
	for line := range strings.Lines(textOut) {
		rows = append(rows, strings.Fields(line))
	}
	wantRows := [][]string{
		{"SPACE", "HOST_EXECUTION", "ALLOWED_CHILD_MODELS", "ALLOWED_SECRET_PLUGINS", "ALLOWED_SESSION_GATEWAY_PLUGINS", "ALLOWED_IMAGE_SIGNERS"},
		{"space-a", "true", "model-1,model-2", "glados-core", "-", "-"},
		{"space-b", "false", "-", "-", "glados-matrix", "12D3KooWGVhTGboSk5zPHWcnuw66ysJ29F8r9RYu75qUTxZ83JL8,12D3KooWJMSrvzA2vZejumpT7o5QZ8BMK4Yb5GYfqiQgXh6d7GoK"},
	}
	if !slices.EqualFunc(rows, wantRows, slices.Equal[[]string]) {
		t.Fatalf("text rows = %q, want %q", rows, wantRows)
	}

	// Run list alias with --space filter and --json output.
	var jsonBuf bytes.Buffer
	app.Writer = &jsonBuf
	if err := app.Run([]string{"spacewave", "device", "policy", "launch", "list", "--state-path", stateDir, "--space", "space-a", "--json"}); err != nil {
		t.Fatal(err)
	}
	jsonOut := jsonBuf.String()
	if !strings.Contains(jsonOut, "space-a") || strings.Contains(jsonOut, "space-b") || !strings.Contains(jsonOut, "glados-core") {
		t.Fatalf("filtered json output unexpected: %s", jsonOut)
	}
}

// TestDevicePolicyLaunchShowReportsSpaceLookupFailure verifies that launch show
// fails instead of printing an empty result when it cannot look up --space.
func TestDevicePolicyLaunchShowReportsSpaceLookupFailure(t *testing.T) {
	// Write a policy file whose only approval does not match the queried name.
	clearStatePathEnv(t)
	clearSocketPathEnv(t)
	stateDir := shortSocketDir(t)
	if err := device_policy.WriteFile(stateDir, &device_policy.DevicePolicy{
		Revision:       1,
		LaunchApproval: []*device_policy.LaunchApproval{{SpaceId: "space-a", HostExecution: true}},
	}); err != nil {
		t.Fatal(err)
	}

	// Run each lookup failure in text and JSON mode.
	errDial := errors.New("daemon is unreachable")
	for _, tc := range []struct {
		name    string
		dialErr error
		args    []string
		want    string
	}{
		{name: "connection text", dialErr: errDial, want: "connect daemon"},
		{name: "connection json", dialErr: errDial, args: []string{"--json"}, want: "connect daemon"},
		{name: "resolution text", args: []string{"--session-index", "0"}, want: "resolve space \"my-space\""},
		{name: "resolution json", args: []string{"--session-index", "0", "--json"}, want: "resolve space \"my-space\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Stub the daemon connection with the case's dial result.
			withDeviceDaemonStub(t, func(string, int) (net.Conn, error) {
				if tc.dialErr != nil {
					return nil, tc.dialErr
				}
				return newTestDaemonConn(t), nil
			}, func(context.Context, string) error {
				return errDial
			})

			// Require the lookup error and no approval output.
			var out bytes.Buffer
			app := &cli.App{Writer: &out, Commands: []*cli.Command{newDeviceCommand(nil)}}
			args := []string{"spacewave", "device", "policy", "launch", "show", "--state-path", stateDir, "--space", "my-space"}
			err := app.Run(append(args, tc.args...))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("launch show error = %v, want %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Fatalf("launch show printed %q after a failed lookup", out.String())
			}
		})
	}
}
