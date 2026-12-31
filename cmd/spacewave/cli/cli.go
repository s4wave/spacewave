//go:build !js

// Package spacewave_cli provides CLI commands for the spacewave CLI binary.
package spacewave_cli

import (
	"fmt"
	"math"

	"github.com/aperturerobotics/cli"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_listener "github.com/s4wave/spacewave/core/resource/listener"
	hydra_cli "github.com/s4wave/spacewave/db/cli"
	hydra_cliutil "github.com/s4wave/spacewave/db/cli/util"
	"github.com/s4wave/spacewave/net/cli/client"
	bifrost_cliutil "github.com/s4wave/spacewave/net/cli/util"
	"github.com/s4wave/spacewave/sdk/cli/runner"
)

// NewCliCommands builds the spacewave CLI commands. The listener status broker
// is the process-shared broker from the composition root. nil builds commands
// with a private broker for tests and read-only command trees. Frees is the
// collector frees switch serve's flags set, shared with the host storage. nil
// keeps frees off. Upgrade is the format upgrade decision serve's and the
// debug commands' flags set, shared with the host storage. nil refuses
// upgrades unless a flag opts in. Cache is the Volume block cache budget
// serve's flags set, shared with the host storage. nil keeps the default.
// DevicePolicy is the Device policy store
// serve loads before it starts the bus, shared with the root resource. nil
// gives serve a store of its own.
func NewCliCommands(
	getBus func() cli_entrypoint.CliBus,
	listenerStatus *resource_listener.StatusBroker,
	frees *CollectorFrees,
	upgrade *FormatUpgrade,
	cache *VolumeCache,
	devicePolicy *device_policy.PolicyStore,
) []*cli.Command {
	// Default to a private listener status broker when none is provided.
	if listenerStatus == nil {
		listenerStatus = resource_listener.NewStatusBroker()
	}

	// Default to frees off on every Volume when no switch is shared.
	if frees == nil {
		frees = NewCollectorFrees()
	}
	if upgrade == nil {
		upgrade = NewFormatUpgrade(nil)
	}
	if cache == nil {
		cache = NewVolumeCache()
	}
	if devicePolicy == nil {
		devicePolicy = &device_policy.PolicyStore{}
	}

	// Assemble the command tree in display order.
	commands := []*cli.Command{
		// Tier 1: entry points
		newLoginCommand(getBus),
		newLogoutCommand(getBus),
		newWhoamiCommand(getBus),
		newPairCommand(getBus),
		newServeCommand(getBus, listenerStatus, frees, upgrade, cache, devicePolicy),
		newServiceCommand(),
		newStopCommand(getBus),
		newStatusCommand(getBus),
		newWebCommand(getBus),
	}
	commands = appendTuiCommand(commands)
	commands = appendInstallCommands(commands)
	return append(
		commands,
		// Tier 2: auth
		newAuthCommand(getBus),

		// Tier 3: data operations
		newBillingCommand(getBus),
		newSpaceCommand(getBus),
		newBackupCommand(getBus),
		newPackCommand(),
		newDeviceCommand(getBus),
		newSSHCommand(),
		newStorageCommand(getBus),
		newFsCommand(getBus),
		newDbCommand(getBus),
		newGitCommand(getBus),
		newCanvasCommand(getBus),
		newFlowgraphCommand(getBus),
		newPromCommand(getBus),
		newK8sCommand(getBus),
		newFunctionCommand(getBus),
		newAptCommand(getBus),
		newForgeCommand(getBus),
		newOSCommand(getBus),
		newPrinterCommand(),
		newScannerCommand(),
		newSandboxCommand(getBus),
		newVmCommand(getBus),
		newPluginCommand(getBus, frees),
		newDebugCommand(getBus, upgrade),
		newBifrostCommand(),
		newHydraCommand(),
		newEvalBldrStarCommand(),

		// Tier 4: plumbing
		newAccountCommand(getBus),
		newSessionCommand(getBus),
		newProviderCommand(getBus),
	)
}

func nativeRunnerConfig() runner.Config {
	return runner.Config{
		ClientFactory:       nativeClientFactory{},
		ClientFlags:         nativeRunnerClientFlags,
		MountSessionTimeout: getStatusMountSessionTimeout,
	}
}

func nativeRunnerClientFlags(sessionIdx *uint) []cli.Flag {
	return clientFlags(nil, sessionIdx)
}

// newBifrostCommand embeds the bifrost CLI command set.
func newBifrostCommand() *cli.Command {
	// Compose the Bifrost client and utility commands with their own context binding.
	var clientArgs client.ClientArgs
	var utilArgs bifrost_cliutil.UtilArgs
	cmd := clientArgs.BuildCommand()
	cmd.Subcommands = append([]*cli.Command{utilArgs.BuildCommand()}, cmd.Subcommands...)
	return cmd
}

// newHydraCommand embeds the hydra storage CLI command set.
func newHydraCommand() *cli.Command {
	// Compose the Hydra client and utility commands with their own context binding.
	var clientArgs hydra_cli.ClientArgs
	var utilArgs hydra_cliutil.UtilArgs
	cmd := clientArgs.BuildHydraCommand()
	cmd.Subcommands = append(cmd.Subcommands, utilArgs.BuildCommand())
	return cmd
}

// clientFlags returns the common flags for client commands.
func clientFlags(statePath *string, sessionIdx *uint) []cli.Flag {
	return []cli.Flag{
		statePathFlag(statePath),
		socketPathFlag(),
		remoteFlag(),
		&cli.UintFlag{
			Name:        "session-index",
			Usage:       "session index to use",
			EnvVars:     []string{"SPACEWAVE_SESSION_INDEX"},
			Value:       1,
			Destination: sessionIdx,
			Action: func(_ *cli.Context, value uint) error {
				if value > math.MaxUint32 {
					return fmt.Errorf("session-index exceeds uint32 range: %d", value)
				}
				return nil
			},
		},
	}
}

func sessionIndex32(value uint) uint32 {
	if value > math.MaxUint32 {
		panic("session index must be validated before conversion")
	}
	return uint32(value) //nolint:gosec // the range check enforces the daemon's uint32 session-index API.
}

func sessionIndexFromInt(value int) (uint32, error) {
	if value <= 0 || uint64(value) > math.MaxUint32 {
		return 0, fmt.Errorf("session index out of range: %d", value)
	}
	return uint32(value), nil //nolint:gosec // the positive MaxUint32 check bounds the URI session index.
}

// sessionIndexOr returns the session index the --session-index flag selects,
// or fallback when the flag is unset (zero or negative).
func sessionIndexOr(flag int, fallback uint32) (uint32, error) {
	if flag <= 0 {
		return fallback, nil
	}
	return sessionIndexFromInt(flag)
}

// daemonClientFlags returns common flags for daemon clients that do not select a session.
func daemonClientFlags(statePath *string) []cli.Flag {
	return []cli.Flag{
		statePathFlag(statePath),
		socketPathFlag(),
		remoteFlag(),
	}
}

// statePathFlag returns the common --state-path flag.
func statePathFlag(dest *string) cli.Flag {
	return &cli.StringFlag{
		Name:        "state-path",
		Aliases:     []string{"s"},
		Usage:       "daemon state directory path",
		EnvVars:     statePathEnvVars,
		Value:       defaultStatePath,
		Destination: dest,
	}
}

// socketPathFlag returns the common connect-only daemon socket flag.
func socketPathFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    "socket-path",
		Usage:   "connect to an existing daemon socket at this exact path",
		EnvVars: socketPathEnvVars,
	}
}
