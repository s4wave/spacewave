//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/fastjson"
	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
)

// newDeviceReclaimCommand creates "spacewave device reclaim".
func newDeviceReclaimCommand() *cli.Command {
	var reason string
	var grace time.Duration
	return &cli.Command{
		Name:  "reclaim",
		Usage: "reclaim this computer from Spacewave Forge and Sandbox work",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "reason",
				Usage:       "optional reason recorded on the local hold",
				Destination: &reason,
			},
			&cli.DurationFlag{
				Name:        "grace",
				Usage:       "grace period before escalating owned process groups to SIGKILL",
				Value:       5 * time.Second,
				Destination: &grace,
			},
			outputFlag(),
		},
		Action: func(c *cli.Context) error {
			return runDeviceReclaim(c, reason, grace, c.String("output"))
		},
	}
}

// newDeviceReleaseCommand creates "spacewave device release".
func newDeviceReleaseCommand() *cli.Command {
	var holdID string
	return &cli.Command{
		Name:  "release",
		Usage: "release a local host reclaim hold so Spacewave may admit work again",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "hold-id",
				Usage:       "only release if the active hold matches this hold ID",
				Destination: &holdID,
			},
			outputFlag(),
		},
		Action: func(c *cli.Context) error {
			return runDeviceRelease(c, holdID, c.String("output"))
		},
	}
}

// runDeviceReclaim persists the per-user hold atomically and stops verified
// Spacewave-owned process groups without requiring a running daemon.
func runDeviceReclaim(c *cli.Context, reason string, grace time.Duration, outputFormat string) error {
	// Save the per-user hold before signaling any tracked process group.
	holdPath := device_reclaim.DefaultHoldPath()
	hold, err := device_reclaim.Reclaim(holdPath, reason)
	if err != nil {
		return err
	}

	// Stop tracked process groups verified by BootID and leader StartTimeTicks.
	ctx := context.Background()
	if c != nil && c.Context != nil {
		ctx = c.Context
	}
	store := device_reclaim.NewProcessStore(device_reclaim.DefaultProcessStoreDir())
	report, err := device_reclaim.ReapTrackedProcesses(ctx, store, grace)
	if err != nil {
		return err
	}
	return writeHostReclaimOutput(hold, report, outputFormat)
}

// runDeviceRelease clears the per-user hold file without requiring a daemon.
func runDeviceRelease(_ *cli.Context, expectedHoldID, outputFormat string) error {
	holdPath := device_reclaim.DefaultHoldPath()
	hold, err := device_reclaim.Release(holdPath, expectedHoldID)
	if err != nil {
		return err
	}
	return writeHostReclaimOutput(hold, device_reclaim.ReclaimReport{}, outputFormat)
}

// hostReclaimSummaryState returns a concise human-readable host reclaim state.
func hostReclaimSummaryState(hold device_reclaim.HoldState, report device_reclaim.ReclaimReport) string {
	switch {
	case hold.Damaged:
		return "held (damaged hold file)"
	case !hold.Held:
		return "available"
	case !report.Free():
		return "stopping"
	default:
		return "free"
	}
}

// writeHostReclaimOutput renders the hold and process reap report in text or JSON.
func writeHostReclaimOutput(hold device_reclaim.HoldState, report device_reclaim.ReclaimReport, outputFormat string) error {
	state := hostReclaimSummaryState(hold, report)
	switch outputFormat {
	case "json", "yaml":
		var a fastjson.Arena
		obj := a.NewObject()
		obj.Set("state", a.NewString(state))
		if hold.Held {
			obj.Set("held", a.NewTrue())
		} else {
			obj.Set("held", a.NewFalse())
		}
		if hold.HoldID != "" {
			obj.Set("holdId", a.NewString(hold.HoldID))
		}
		if hold.Reason != "" {
			obj.Set("reason", a.NewString(hold.Reason))
		}
		if hold.UpdatedAt != "" {
			obj.Set("updatedAt", a.NewString(hold.UpdatedAt))
		}
		if hold.Damaged {
			obj.Set("damaged", a.NewTrue())
			obj.Set("damageError", a.NewString(hold.DamageError))
		}
		obj.Set("stoppedCount", a.NewNumberInt(len(report.Stopped)))
		obj.Set("droppedStaleCount", a.NewNumberInt(len(report.DroppedStale)))
		obj.Set("orphanedGroupCount", a.NewNumberInt(len(report.OrphanedGroups)))
		obj.Set("stillRunningCount", a.NewNumberInt(len(report.StillRunning)))
		return formatOutput(obj.MarshalTo(nil), outputFormat)
	default:
		fields := [][2]string{
			{"Host Reclaim", strings.ToUpper(state[:1]) + state[1:]},
		}
		if hold.HoldID != "" {
			fields = append(fields, [2]string{"Hold ID", hold.HoldID})
		}
		if hold.Reason != "" {
			fields = append(fields, [2]string{"Reason", hold.Reason})
		}
		if hold.Damaged {
			fields = append(fields, [2]string{"Damage", hold.DamageError})
		}
		if len(report.Stopped) > 0 {
			fields = append(fields, [2]string{"Stopped Groups", fmt.Sprintf("%d", len(report.Stopped))})
		}
		if len(report.OrphanedGroups) > 0 {
			fields = append(fields, [2]string{"Orphaned Groups", fmt.Sprintf("%d (leader exited; not signaled)", len(report.OrphanedGroups))})
		}
		if len(report.StillRunning) > 0 {
			fields = append(fields, [2]string{"Still Running", fmt.Sprintf("%d", len(report.StillRunning))})
		}
		for _, field := range fields {
			fmt.Printf("%-18s %s\n", field[0]+":", field[1])
		}
		return nil
	}
}
