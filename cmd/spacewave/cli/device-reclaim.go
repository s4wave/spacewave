//go:build !js

package spacewave_cli

import (
	"context"
	"os"
	"strconv"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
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

// runDeviceReclaim persists the per-user hold atomically and stops the recorded
// process groups whose daemon is gone. It needs no running daemon. A running
// daemon follows the hold and stops its own work.
func runDeviceReclaim(c *cli.Context, reason string, grace time.Duration, outputFormat string) error {
	// Save the per-user hold before signaling any tracked process group.
	hold, err := device_reclaim.Reclaim(device_reclaim.DefaultHoldPath(), reason)
	if err != nil {
		return err
	}

	// Stop the process groups that no daemon can stop anymore.
	ctx := context.Background()
	if c != nil && c.Context != nil {
		ctx = c.Context
	}
	store := device_reclaim.NewProcessStore(device_reclaim.DefaultProcessStoreDir())
	report, reapErr := device_reclaim.ReapTrackedProcesses(ctx, store, grace)

	// Show the saved hold also when a stop failed.
	if err := writeHostReclaimOutput(newHostReclaimStatus(hold, report), outputFormat); err != nil {
		return err
	}
	return errors.Wrap(reapErr, "computer is held, but stopping recorded processes failed")
}

// runDeviceRelease clears the per-user hold file without requiring a daemon.
func runDeviceRelease(_ *cli.Context, expectedHoldID, outputFormat string) error {
	hold, err := device_reclaim.Release(device_reclaim.DefaultHoldPath(), expectedHoldID)
	if err != nil {
		return err
	}
	return writeHostReclaimOutput(newHostReclaimStatus(hold, device_reclaim.ReclaimReport{}), outputFormat)
}

// Host reclaim states, as JSON output names them.
const (
	// hostReclaimAvailable means that no hold is saved.
	hostReclaimAvailable = "available"
	// hostReclaimHeld means that a hold is saved. It does not say that the
	// computer is free: no daemon confirms its stop yet, and Spacewave does not
	// record every process it starts.
	hostReclaimHeld = "held"
	// hostReclaimDamaged means that the hold file is unreadable and counts as held.
	hostReclaimDamaged = "damaged"
)

// hostReclaimStatus is what the CLI knows about the hold on this computer.
type hostReclaimStatus struct {
	// Hold is the saved hold.
	Hold device_reclaim.HoldState
	// State is one of the host reclaim states.
	State string
	// Summary is State in words.
	Summary string
	// Stopped is how many recorded process groups have exited.
	Stopped int
	// Remaining names each recorded process group that may still run.
	Remaining []string
}

// readHostReclaimStatus reads the hold and the process records of this user.
func readHostReclaimStatus() hostReclaimStatus {
	// Look for remaining processes only while the computer is held.
	hold := device_reclaim.ReadHold(device_reclaim.DefaultHoldPath())
	if !hold.Held {
		return newHostReclaimStatus(hold, device_reclaim.ReclaimReport{})
	}
	store := device_reclaim.NewProcessStore(device_reclaim.DefaultProcessStoreDir())
	report, err := device_reclaim.InspectTrackedProcesses(store)
	status := newHostReclaimStatus(hold, report)
	if err != nil {
		status.Remaining = append(status.Remaining, "unknown processes: "+err.Error())
	}
	return status
}

// newHostReclaimStatus describes hold and what report found.
func newHostReclaimStatus(hold device_reclaim.HoldState, report device_reclaim.ReclaimReport) hostReclaimStatus {
	// Describe the hold.
	status := hostReclaimStatus{Hold: hold, Stopped: len(report.Stopped)}
	switch {
	case hold.Damaged:
		status.State, status.Summary = hostReclaimDamaged, "Held (damaged hold file)"
	case hold.Held:
		status.State, status.Summary = hostReclaimHeld, "Held (cannot confirm all processes stopped)"
	default:
		status.State, status.Summary = hostReclaimAvailable, "Available"
	}

	// Name every recorded group that may still run, and why it does.
	for _, group := range []struct {
		// records are the groups.
		records []device_reclaim.ProcessRecord
		// why says what keeps them.
		why string
	}{
		{report.DaemonOwned, "its daemon must stop it"},
		{report.StillRunning, "still running"},
		{report.OrphanedGroups, "its first process exited; not signaled"},
	} {
		for _, rec := range group.records {
			status.Remaining = append(status.Remaining, rec.JobKey+" (process group "+strconv.Itoa(rec.PGID)+"): "+group.why)
		}
	}
	for _, rec := range report.Unaccounted {
		status.Remaining = append(status.Remaining, "unknown process in "+rec.Name+": "+rec.Reason)
	}
	return status
}

// writeHostReclaimOutput renders the status in text or JSON.
func writeHostReclaimOutput(status hostReclaimStatus, outputFormat string) error {
	hold := status.Hold
	switch outputFormat {
	case "json", "yaml":
		// Report the hold.
		var a fastjson.Arena
		obj := a.NewObject()
		obj.Set("state", a.NewString(status.State))
		obj.Set("summary", a.NewString(status.Summary))
		setDeviceJSONString(&a, obj, "holdId", hold.HoldID)
		setDeviceJSONString(&a, obj, "reason", hold.Reason)
		setDeviceJSONString(&a, obj, "updatedAt", hold.UpdatedAt)
		setDeviceJSONString(&a, obj, "damageError", hold.DamageError)

		// Report the recorded process groups.
		obj.Set("stoppedCount", a.NewNumberInt(status.Stopped))
		setDeviceJSONStrings(&a, obj, "remaining", status.Remaining)
		return formatOutput(obj.MarshalTo(nil), outputFormat)
	default:
		// List the hold, then each group that remains.
		fields := [][2]string{{"Host Reclaim", status.Summary}}
		for _, field := range [][2]string{{"Hold ID", hold.HoldID}, {"Reason", hold.Reason}, {"Damage", hold.DamageError}} {
			if field[1] != "" {
				fields = append(fields, field)
			}
		}
		if status.Stopped != 0 {
			fields = append(fields, [2]string{"Stopped Groups", strconv.Itoa(status.Stopped)})
		}
		for _, remaining := range status.Remaining {
			fields = append(fields, [2]string{"Remaining", remaining})
		}
		writeFields(os.Stdout, fields)
		return nil
	}
}

// setDeviceJSONStrings sets key to values unless there are none.
func setDeviceJSONStrings(a *fastjson.Arena, obj *fastjson.Value, key string, values []string) {
	// Omit an empty list.
	if len(values) == 0 {
		return
	}
	list := a.NewArray()
	for i, value := range values {
		list.SetArrayItem(i, a.NewString(value))
	}
	obj.Set(key, list)
}
