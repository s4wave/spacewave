//go:build !js

package spacewave_cli

import (
	"bytes"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
)

// devicePolicyLaunchArgs selects the daemon and Space whose launch approval changes.
type devicePolicyLaunchArgs struct {
	// statePath is the daemon state directory holding the policy file.
	statePath string
	// sessionIdx is the session that resolves the Space name.
	sessionIdx int
	// space is the Space ID or name the approval covers.
	space string
	// hostExecution permits the ordinary host launcher.
	hostExecution bool
	// autoApprovePlugins automatically approves plugin manifest roots in this Space.
	autoApprovePlugins bool
	// childModels are the additional child model selectors granted.
	childModels cli.StringSlice
	// secretPlugins are the plugins granted the Space's Secrets.
	secretPlugins cli.StringSlice
	// sessionGatewayPlugins are the plugins granted cross-account session gateway access.
	sessionGatewayPlugins cli.StringSlice
	// imageSigners are the peers whose signed OS releases may be sandbox roots.
	imageSigners cli.StringSlice
	// jsonOutput prints launch approvals as JSON instead of a table.
	jsonOutput bool
}

// newDevicePolicyLaunchCommand builds the launch approval command group.
func newDevicePolicyLaunchCommand() *cli.Command {
	return &cli.Command{
		Name:  "launch",
		Usage: "manage which execution profiles this Device launches for each Space",
		Subcommands: []*cli.Command{
			newDevicePolicyLaunchShowCommand(),
			newDevicePolicyLaunchApproveCommand(),
			newDevicePolicyLaunchRevokeCommand(),
		},
	}
}

// newDevicePolicyLaunchShowCommand builds the launch show subcommand.
func newDevicePolicyLaunchShowCommand() *cli.Command {
	args := &devicePolicyLaunchArgs{}
	return &cli.Command{
		Name:    "show",
		Aliases: []string{"list"},
		Usage:   "show this Device's launch approvals",
		Flags:   args.BuildShowFlags(),
		Action:  args.RunShow,
	}
}

// newDevicePolicyLaunchApproveCommand builds the launch approve subcommand.
func newDevicePolicyLaunchApproveCommand() *cli.Command {
	args := &devicePolicyLaunchArgs{}
	return &cli.Command{
		Name:   "approve",
		Usage:  "set this Device's launch approval for a Space, replacing any earlier one",
		Flags:  args.BuildApproveFlags(),
		Action: args.RunApprove,
	}
}

// newDevicePolicyLaunchRevokeCommand builds the launch revoke subcommand.
func newDevicePolicyLaunchRevokeCommand() *cli.Command {
	args := &devicePolicyLaunchArgs{}
	return &cli.Command{
		Name:   "revoke",
		Usage:  "remove this Device's launch approval for a Space",
		Flags:  args.BuildFlags(),
		Action: args.RunRevoke,
	}
}

// BuildFlags returns the daemon and Space selection flags.
func (a *devicePolicyLaunchArgs) BuildFlags() []cli.Flag {
	return append(daemonClientFlags(&a.statePath),
		&cli.IntFlag{
			Name:        "session-index",
			Usage:       "session index that resolves the Space name",
			EnvVars:     []string{"SPACEWAVE_SESSION_INDEX"},
			Value:       1,
			Destination: &a.sessionIdx,
		},
		&cli.StringFlag{
			Name:        "space",
			Usage:       "Space ID or name the approval covers",
			Required:    true,
			Destination: &a.space,
		},
	)
}

// BuildShowFlags returns the daemon, optional Space filter, and JSON output flags.
func (a *devicePolicyLaunchArgs) BuildShowFlags() []cli.Flag {
	return append(daemonClientFlags(&a.statePath),
		&cli.IntFlag{
			Name:        "session-index",
			Usage:       "session index that resolves the Space name",
			EnvVars:     []string{"SPACEWAVE_SESSION_INDEX"},
			Value:       1,
			Destination: &a.sessionIdx,
		},
		&cli.StringFlag{
			Name:        "space",
			Usage:       "Space ID or name to filter launch approvals",
			Destination: &a.space,
		},
		&cli.BoolFlag{
			Name:        "json",
			Usage:       "output launch approvals as JSON",
			Destination: &a.jsonOutput,
		},
	)
}

// BuildApproveFlags returns the selection flags and the granted profile.
func (a *devicePolicyLaunchArgs) BuildApproveFlags() []cli.Flag {
	return append(a.BuildFlags(),
		&cli.BoolFlag{
			Name:        "host-execution",
			Usage:       "run this Space's work directly on this Device with no process sandbox",
			Destination: &a.hostExecution,
		},
		&cli.BoolFlag{
			Name:        "auto-approve-plugins",
			Usage:       "automatically approve plugin manifest roots published in this Space without manual per-revision approval",
			Destination: &a.autoApprovePlugins,
		},
		&cli.StringSliceFlag{
			Name:        "allow-child-model",
			Usage:       "grant agents launched for this Space an additional child model selector",
			Destination: &a.childModels,
		},
		&cli.StringSliceFlag{
			Name:        "allow-secret-plugin",
			Usage:       "let this plugin read, create and write the Space's Secrets when the Space loads it, such as glados-core",
			Destination: &a.secretPlugins,
		},
		&cli.StringSliceFlag{
			Name:        "allow-session-gateway-plugin",
			Usage:       "let this plugin list and mount Sessions and Spaces across accounts when the Space loads it, such as glados-matrix",
			Destination: &a.sessionGatewayPlugins,
		},
		&cli.StringSliceFlag{
			Name:        "allow-image-signer",
			Usage:       "run Spacewave OS releases this peer ID signed as the root of the Space's sandboxes",
			Destination: &a.imageSigners,
		},
	)
}

// RunApprove replaces the Space's launch approval with the flags' profile.
func (a *devicePolicyLaunchArgs) RunApprove(c *cli.Context) error {
	// Normalize the granted child models, plugins and image signers.
	models, err := uniqueFlagValues(a.childModels.Value(), "child model selector")
	if err != nil {
		return err
	}
	secretPlugins, err := uniqueFlagValues(a.secretPlugins.Value(), "Secret plugin ID")
	if err != nil {
		return err
	}
	sessionGatewayPlugins, err := uniqueFlagValues(a.sessionGatewayPlugins.Value(), "session gateway plugin ID")
	if err != nil {
		return err
	}
	imageSigners, err := uniqueFlagValues(a.imageSigners.Value(), "image signer peer ID")
	if err != nil {
		return err
	}

	// Replace the Space's entry, or append one.
	return runDevicePolicyMutation(c, a.statePath, func(client *sdkClient, policy *device_policy.DevicePolicy) error {
		// Resolve the named Space in the daemon's session.
		spaceID, err := a.resolveSpace(c, client)
		if err != nil {
			return err
		}

		// Swap the Space's entry for the new profile.
		approval := &device_policy.LaunchApproval{
			SpaceId:                 spaceID,
			HostExecution:           a.hostExecution,
			AllowedChildModels:      models,
			SecretPluginIds:         secretPlugins,
			SessionGatewayPluginIds: sessionGatewayPlugins,
			ImageSignerIds:          imageSigners,
			AutoApprovePlugins:      a.autoApprovePlugins,
		}
		policy.LaunchApproval = slices.DeleteFunc(policy.LaunchApproval, func(entry *device_policy.LaunchApproval) bool {
			return entry.GetSpaceId() == spaceID
		})
		policy.LaunchApproval = append(policy.LaunchApproval, approval)
		return nil
	})
}

// RunRevoke removes the Space's launch approval.
func (a *devicePolicyLaunchArgs) RunRevoke(c *cli.Context) error {
	return runDevicePolicyMutation(c, a.statePath, func(client *sdkClient, policy *device_policy.DevicePolicy) error {
		// Resolve the named Space in the daemon's session.
		spaceID, err := a.resolveSpace(c, client)
		if err != nil {
			return err
		}

		// Drop the Space's entry, refusing a revoke that changes nothing.
		before := len(policy.LaunchApproval)
		policy.LaunchApproval = slices.DeleteFunc(policy.LaunchApproval, func(entry *device_policy.LaunchApproval) bool {
			return entry.GetSpaceId() == spaceID
		})
		if len(policy.LaunchApproval) == before {
			return errors.Errorf("this Device holds no launch approval for space %q", spaceID)
		}
		return nil
	})
}

// resolveSpace resolves the --space name to its Space ID in the selected session.
func (a *devicePolicyLaunchArgs) resolveSpace(c *cli.Context, client *sdkClient) (string, error) {
	// Mount the selected session for its Space list.
	sessionIdx, err := sessionIndexFromInt(a.sessionIdx)
	if err != nil {
		return "", err
	}
	sess, err := client.mountSession(c.Context, sessionIdx)
	if err != nil {
		return "", err
	}
	defer sess.Release()
	return client.resolveSpaceID(c.Context, sess, a.space)
}

// uniqueFlagValues trims values and keeps each once in argument order,
// refusing a blank value of the kind described by what.
func uniqueFlagValues(values []string, what string) ([]string, error) {
	var out []string
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, errors.Errorf("%s is required", what)
		}
		if _, ok := seen[value]; !ok {
			seen[value] = struct{}{}
			out = append(out, value)
		}
	}
	return out, nil
}

// RunShow prints the Device's launch approvals as a table or JSON.
func (a *devicePolicyLaunchArgs) RunShow(c *cli.Context) error {
	// Read the policy file from the resolved daemon state directory.
	resolvedStatePath, _, err := resolveDeviceDaemonPaths(c, a.statePath)
	if err != nil {
		return err
	}
	policy, err := device_policy.ReadFile(resolvedStatePath)
	if err != nil {
		return err
	}

	// Filter approvals to --space when provided, resolving names through the
	// daemon if needed. A failed lookup is an error, never an empty result.
	entries := policy.GetLaunchApproval()
	if space := strings.TrimSpace(a.space); space != "" {
		matched := filterLaunchApprovals(entries, space)
		if len(matched) == 0 {
			client, err := connectDaemonWithResolvedFallback(c.Context, c, resolvedStatePath)
			if err != nil {
				return errors.Wrap(err, "connect daemon")
			}
			defer client.close()
			spaceID, err := a.resolveSpace(c, client)
			if err != nil {
				return errors.Wrapf(err, "resolve space %q", space)
			}
			matched = filterLaunchApprovals(entries, spaceID)
		}
		entries = matched
	}

	// Write the formatted approvals to the CLI output writer.
	out := io.Writer(os.Stdout)
	if c != nil && c.App != nil && c.App.Writer != nil {
		out = c.App.Writer
	}
	return writeDevicePolicyLaunchApprovals(out, entries, a.jsonOutput)
}

// filterLaunchApprovals returns approvals whose SpaceId matches spaceID.
func filterLaunchApprovals(entries []*device_policy.LaunchApproval, spaceID string) []*device_policy.LaunchApproval {
	var out []*device_policy.LaunchApproval
	for _, entry := range entries {
		if entry.GetSpaceId() == spaceID {
			out = append(out, entry)
		}
	}
	return out
}

// writeDevicePolicyLaunchApprovals writes launch approvals as JSON or aligned text columns.
func writeDevicePolicyLaunchApprovals(out io.Writer, entries []*device_policy.LaunchApproval, asJSON bool) error {
	// Encode the approvals as a JSON array when --json is set.
	if asJSON {
		var buf bytes.Buffer
		buf.WriteByte('[')
		for i, entry := range entries {
			if i > 0 {
				buf.WriteByte(',')
			}
			raw, err := entry.MarshalJSON()
			if err != nil {
				return err
			}
			buf.Write(raw)
		}
		buf.WriteString("]\n")
		_, err := out.Write(buf.Bytes())
		return err
	}

	// Format the approvals as aligned text columns.
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := io.WriteString(tw, "SPACE\tHOST_EXECUTION\tAUTO_APPROVE_PLUGINS\tALLOWED_CHILD_MODELS\tALLOWED_SECRET_PLUGINS\t"+
		"ALLOWED_SESSION_GATEWAY_PLUGINS\tALLOWED_IMAGE_SIGNERS\n"); err != nil {
		return err
	}
	for _, entry := range entries {
		line := strings.Join([]string{
			entry.GetSpaceId(),
			strconv.FormatBool(entry.GetHostExecution()),
			strconv.FormatBool(entry.GetAutoApprovePlugins()),
			formatLaunchGrants(entry.GetAllowedChildModels()),
			formatLaunchGrants(entry.GetSecretPluginIds()),
			formatLaunchGrants(entry.GetSessionGatewayPluginIds()),
			formatLaunchGrants(entry.GetImageSignerIds()),
		}, "\t") + "\n"
		if _, err := io.WriteString(tw, line); err != nil {
			return err
		}
	}
	return tw.Flush()
}

// formatLaunchGrants joins the granted values with commas, or returns "-" when
// the approval grants none.
func formatLaunchGrants(values []string) string {
	if len(values) == 0 {
		return "-"
	}
	return strings.Join(values, ",")
}
