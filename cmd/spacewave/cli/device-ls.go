//go:build !js

package spacewave_cli

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"sigs.k8s.io/yaml"
)

// deviceLsArgs selects the Space and optional label filters for device ls.
type deviceLsArgs struct {
	statePath  string
	sessionIdx uint
	spaceID    string
	output     string
	labels     cli.StringSlice
}

// newDeviceLsCommand builds the device ls subcommand.
func newDeviceLsCommand() *cli.Command {
	args := &deviceLsArgs{}
	return &cli.Command{
		Name:    "ls",
		Aliases: []string{"list"},
		Usage:   "list Devices enrolled in a Space",
		Flags:   args.BuildFlags(),
		Action:  args.Run,
	}
}

// BuildFlags returns flags for device ls.
func (a *deviceLsArgs) BuildFlags() []cli.Flag {
	return append(
		clientFlags(&a.statePath, &a.sessionIdx),
		&cli.StringFlag{
			Name:        "space",
			Usage:       "Space ID or name (default: the only Space)",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: &a.spaceID,
		},
		&cli.StringSliceFlag{
			Name:        "label",
			Aliases:     []string{"l"},
			Usage:       "filter by label key=value (repeatable)",
			Destination: &a.labels,
		},
		&cli.StringFlag{
			Name:        "output",
			Aliases:     []string{"o"},
			Usage:       "output format (text/json/yaml)",
			Value:       "text",
			Destination: &a.output,
		},
	)
}

// Run lists all matching Devices in the selected Space.
func (a *deviceLsArgs) Run(c *cli.Context) error {
	// Parse optional label selectors before mounting the Space.
	filters := make(map[string]string)
	for _, raw := range a.labels.Value() {
		k, v, ok := strings.Cut(raw, "=")
		if !ok || k == "" {
			return errors.Errorf("label filter %q must use key=value", raw)
		}
		filters[k] = v
	}

	// Mount the Space World engine and read all Devices.
	ctx := c.Context
	engine, release, _, err := mountSpaceWorldEngine(ctx, c, a.statePath, a.sessionIdx, a.spaceID)
	if err != nil {
		return err
	}
	defer release()
	entries, err := listDevicesInWorld(ctx, engine)
	if err != nil {
		return err
	}

	// Filter Devices by label selector and format output.
	filtered := make([]deviceEntry, 0, len(entries))
	for _, e := range entries {
		if matchesDeviceLabels(e.device.EffectiveLabels(e.key), filters) {
			filtered = append(filtered, e)
		}
	}
	if a.output == "json" || a.output == "yaml" {
		return writeDeviceListStructured(filtered, a.output)
	}
	return writeDeviceListTable(filtered)
}

// matchesDeviceLabels reports whether labels satisfies every key=value filter.
func matchesDeviceLabels(labels, filters map[string]string) bool {
	// Require every filter key to match its exact value.
	for k, v := range filters {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// writeDeviceListTable prints Devices in a tab-aligned summary table.
func writeDeviceListTable(entries []deviceEntry) error {
	// Format each Device with its key, label, liveness, arch, and capabilities.
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "DEVICE\tLABEL\tLIVENESS\tARCH\tCAPABILITIES")
	for _, e := range entries {
		arch := e.device.EffectiveLabels(e.key)["kubernetes.io/arch"]
		liveness := strings.TrimPrefix(e.device.GetLastStatus().GetLiveness().String(), "DEVICE_LIVENESS_")
		var caps []string
		for _, capVal := range e.device.GetCapabilities() {
			if capVal.GetKind() != "" {
				caps = append(caps, capVal.GetKind())
			}
		}
		slices.Sort(caps)
		caps = slices.Compact(caps)
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			e.key,
			e.device.GetLabel(),
			liveness,
			arch,
			strings.Join(caps, ","),
		)
	}
	return tw.Flush()
}

// writeDeviceListStructured prints Devices as JSON or YAML.
func writeDeviceListStructured(entries []deviceEntry, format string) error {
	// Build a reflection-free JSON array via fastjson.Arena.
	var arena fastjson.Arena
	arr := arena.NewArray()
	for i, e := range entries {
		obj := arena.NewObject()
		obj.Set("key", arena.NewString(e.key))
		obj.Set("label", arena.NewString(e.device.GetLabel()))
		obj.Set("peerId", arena.NewString(e.device.GetPeerId()))
		liveness := strings.TrimPrefix(e.device.GetLastStatus().GetLiveness().String(), "DEVICE_LIVENESS_")
		obj.Set("liveness", arena.NewString(liveness))
		arr.SetArrayItem(i, obj)
	}
	data := arr.MarshalTo(nil)
	if format == "yaml" {
		var err error
		data, err = yaml.JSONToYAML(data)
		if err != nil {
			return err
		}
	}
	_, err := fmt.Println(string(data))
	return err
}
