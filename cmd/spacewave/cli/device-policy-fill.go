//go:build !js

package spacewave_cli

import (
	"math"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
)

// devicePolicyFillArgs configures daemon-local background fill eligibility and
// Forge Worker queue depth backpressure for this Device.
type devicePolicyFillArgs struct {
	// statePath is the daemon state directory holding the policy file.
	statePath string
	// enabled opts this Device into low-priority background fill work.
	enabled bool
	// maxQueueDepth caps active and queued Forge Worker jobs before fill pauses.
	maxQueueDepth uint
}

// newDevicePolicyFillCommand builds the daemon-local fill policy command group.
func newDevicePolicyFillCommand() *cli.Command {
	return &cli.Command{
		Name:  "fill",
		Usage: "manage daemon-local background fill eligibility and backpressure",
		Subcommands: []*cli.Command{
			newDevicePolicyFillSetCommand(),
		},
	}
}

// newDevicePolicyFillSetCommand builds the fill set subcommand.
func newDevicePolicyFillSetCommand() *cli.Command {
	args := &devicePolicyFillArgs{}
	return &cli.Command{
		Name:   "set",
		Usage:  "set daemon-local background fill eligibility and queue depth cap",
		Flags:  args.BuildFlags(),
		Action: args.RunSet,
	}
}

// BuildFlags returns the daemon selection and fill policy flags.
func (a *devicePolicyFillArgs) BuildFlags() []cli.Flag {
	return append(daemonClientFlags(&a.statePath),
		&cli.BoolFlag{
			Name:        "enabled",
			Usage:       "allow low-priority background fill work on this Device",
			Destination: &a.enabled,
		},
		&cli.UintFlag{
			Name:        "max-queue-depth",
			Usage:       "pause background fill when Forge Worker active/queued jobs reach this count (0 uses default 2)",
			Destination: &a.maxQueueDepth,
		},
	)
}

// RunSet updates DevicePolicy.fill_policy on disk and reloads the local daemon.
func (a *devicePolicyFillArgs) RunSet(c *cli.Context) error {
	// Validate explicit flag presence and numeric bounds before connecting to the daemon.
	setEnabled := c.IsSet("enabled")
	setMaxDepth := c.IsSet("max-queue-depth")
	if !setEnabled && !setMaxDepth {
		return errors.New("specify --enabled and/or --max-queue-depth")
	}
	if a.maxQueueDepth > math.MaxUint32 {
		return errors.New("--max-queue-depth exceeds uint32 range")
	}
	maxDepth := uint32(a.maxQueueDepth)

	// Mutate policy.json under the next revision and reload the daemon.
	return runDevicePolicyMutation(c, a.statePath, func(_ *sdkClient, policy *device_policy.DevicePolicy) error {
		applyFillPolicyMutation(policy, setEnabled, a.enabled, setMaxDepth, maxDepth)
		return nil
	})
}

// applyFillPolicyMutation updates requested fields of policy.FillPolicy while
// preserving untouched settings.
func applyFillPolicyMutation(
	policy *device_policy.DevicePolicy,
	setEnabled, enabled bool,
	setMaxDepth bool,
	maxDepth uint32,
) {
	// Clone any prior fill policy or initialize a fresh record.
	fill := policy.GetFillPolicy().CloneVT()
	if fill == nil {
		fill = &device_policy.DeviceFillPolicy{}
	}
	if setEnabled {
		fill.FillEnabled = enabled
	}
	if setMaxDepth {
		fill.MaxFillQueueDepth = maxDepth
	}
	policy.FillPolicy = fill
}
