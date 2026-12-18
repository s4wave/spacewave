//go:build !js

package spacewave_cli

import (
	"os"
	"slices"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
)

// deviceCatalogAddArgs captures flags for `spacewave device catalog add`.
type deviceCatalogAddArgs struct {
	// statePath is the daemon state directory holding the policy file.
	statePath string
	// sessionIdx selects the session resolving the catalog Space name/ID.
	sessionIdx int
}

// deviceCatalogRemoveArgs captures flags for `spacewave device catalog remove`.
type deviceCatalogRemoveArgs struct {
	// statePath is the daemon state directory holding the policy file.
	statePath string
	// sessionIdx selects the session resolving the catalog Space name/ID.
	sessionIdx int
}

// deviceCatalogListArgs captures flags for `spacewave device catalog list`.
type deviceCatalogListArgs struct {
	// statePath is the daemon state directory holding the policy file.
	statePath string
	// output selects "text" or "json".
	output string
}

// newDeviceCatalogCommand builds the `spacewave device catalog` command group.
func newDeviceCatalogCommand() *cli.Command {
	return &cli.Command{
		Name:  "catalog",
		Usage: "manage Device-approved shared plugin catalog Spaces",
		Subcommands: []*cli.Command{
			newDeviceCatalogAddCommand(),
			newDeviceCatalogRemoveCommand(),
			newDeviceCatalogListCommand(),
		},
	}
}

// newDeviceCatalogAddCommand builds `spacewave device catalog add <space>`.
func newDeviceCatalogAddCommand() *cli.Command {
	args := &deviceCatalogAddArgs{}
	return &cli.Command{
		Name:      "add",
		Usage:     "approve a Space as a shared plugin catalog on this Device",
		ArgsUsage: "<catalog-space>",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "state-path",
				Usage:       "daemon state directory (default: standard spacewave state directory)",
				Destination: &args.statePath,
			},
			&cli.IntFlag{
				Name:        "session-index",
				Aliases:     []string{"session"},
				Usage:       "session index resolving the catalog Space",
				EnvVars:     []string{"SPACEWAVE_SESSION_INDEX"},
				Value:       1,
				Destination: &args.sessionIdx,
			},
		},
		Action: args.Run,
	}
}

// newDeviceCatalogRemoveCommand builds `spacewave device catalog remove <space>`.
func newDeviceCatalogRemoveCommand() *cli.Command {
	args := &deviceCatalogRemoveArgs{}
	return &cli.Command{
		Name:      "remove",
		Usage:     "remove a Space from this Device's approved plugin catalogs",
		ArgsUsage: "<catalog-space>",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "state-path",
				Usage:       "daemon state directory (default: standard spacewave state directory)",
				Destination: &args.statePath,
			},
			&cli.IntFlag{
				Name:        "session-index",
				Aliases:     []string{"session"},
				Usage:       "session index resolving the catalog Space",
				EnvVars:     []string{"SPACEWAVE_SESSION_INDEX"},
				Value:       1,
				Destination: &args.sessionIdx,
			},
		},
		Action: args.Run,
	}
}

// newDeviceCatalogListCommand builds `spacewave device catalog list`.
func newDeviceCatalogListCommand() *cli.Command {
	args := &deviceCatalogListArgs{}
	return &cli.Command{
		Name:  "list",
		Usage: "list Device-approved plugin catalog Spaces",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "state-path",
				Usage:       "daemon state directory (default: standard spacewave state directory)",
				Destination: &args.statePath,
			},
			&cli.StringFlag{
				Name:        "output",
				Value:       "text",
				Usage:       "output format: text or json",
				Destination: &args.output,
			},
		},
		Action: args.Run,
	}
}

// Run adds a catalog Space to DevicePolicy.plugin_catalog_space and reloads the daemon.
func (a *deviceCatalogAddArgs) Run(c *cli.Context) error {
	// Require one positional Space name or ID.
	if c.NArg() != 1 {
		return errors.New("pass <catalog-space>")
	}
	spaceName := strings.TrimSpace(c.Args().Get(0))
	if spaceName == "" {
		return errors.New("catalog Space name cannot be empty")
	}

	// Resolve the SpaceAddress against the daemon and persist it idempotently.
	return runDevicePolicyMutation(c, a.statePath, func(client *sdkClient, policy *device_policy.DevicePolicy) error {
		// Look up the catalog Space address and append if not already approved.
		addr, err := resolveSpaceAddress(c.Context, client, a.sessionIdx, spaceName)
		if err != nil {
			return errors.Wrap(err, "resolve catalog Space")
		}
		if device_policy.IsPluginCatalogSpaceApproved(policy, addr) {
			return nil
		}
		policy.PluginCatalogSpace = append(policy.PluginCatalogSpace, addr)
		return nil
	})
}

// Run removes a catalog Space from DevicePolicy.plugin_catalog_space and reloads the daemon.
func (a *deviceCatalogRemoveArgs) Run(c *cli.Context) error {
	// Require one positional Space name or ID.
	if c.NArg() != 1 {
		return errors.New("pass <catalog-space>")
	}
	spaceName := strings.TrimSpace(c.Args().Get(0))
	if spaceName == "" {
		return errors.New("catalog Space name cannot be empty")
	}

	// Remove matching entries by Space ID (or resolved SpaceAddress) and refuse no-op removal.
	return runDevicePolicyMutation(c, a.statePath, func(client *sdkClient, policy *device_policy.DevicePolicy) error {
		// Delete by Space ID first, then fall back to resolved SpaceAddress lookup.
		before := len(policy.PluginCatalogSpace)
		policy.PluginCatalogSpace = slices.DeleteFunc(policy.PluginCatalogSpace, func(existing *device_policy.SpaceAddress) bool {
			return existing.GetSpaceId() == spaceName
		})
		if len(policy.PluginCatalogSpace) == before && client != nil {
			if addr, err := resolveSpaceAddress(c.Context, client, a.sessionIdx, spaceName); err == nil {
				policy.PluginCatalogSpace = slices.DeleteFunc(policy.PluginCatalogSpace, func(existing *device_policy.SpaceAddress) bool {
					return device_policy.SpaceAddressEqual(existing, addr)
				})
			}
		}
		if len(policy.PluginCatalogSpace) == before {
			return errors.Errorf("no approved plugin catalog Space %q found", spaceName)
		}
		return nil
	})
}

// Run prints the Device's approved plugin catalog Spaces.
func (a *deviceCatalogListArgs) Run(c *cli.Context) error {
	// Read the persisted Device policy from the resolved state directory.
	resolvedStatePath, _, err := resolveDeviceDaemonPaths(c, a.statePath)
	if err != nil {
		return err
	}
	policy, err := device_policy.ReadFile(resolvedStatePath)
	if err != nil {
		return err
	}

	// Render either JSON or concise human-readable text.
	if strings.EqualFold(strings.TrimSpace(a.output), "json") {
		outPolicy := &device_policy.DevicePolicy{
			Revision:           policy.GetRevision(),
			PluginCatalogSpace: policy.GetPluginCatalogSpace(),
		}
		data, err := outPolicy.MarshalJSON()
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(append(data, '\n'))
		return err
	}
	if len(policy.GetPluginCatalogSpace()) == 0 {
		_, err = os.Stdout.WriteString("No approved plugin catalog Spaces configured.\n")
		return err
	}
	var b strings.Builder
	for _, addr := range policy.GetPluginCatalogSpace() {
		b.WriteString(addr.GetSpaceId())
		b.WriteString(" (")
		b.WriteString(addr.GetProviderId())
		b.WriteString("/")
		b.WriteString(addr.GetAccountId())
		b.WriteString(")\n")
	}
	_, err = os.Stdout.WriteString(b.String())
	return err
}
