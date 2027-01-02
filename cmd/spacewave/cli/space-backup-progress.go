//go:build !js

package spacewave_cli

import (
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
)

// backupSpinnerFrames are the braille spinner frames cycled on each update.
var backupSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// backupProgressDisplay renders an rclone-style live multi-line progress block
// for space backup run, updating in place on a terminal and leaving the final
// settled summary in scrollback.
type backupProgressDisplay struct {
	// out receives the rendered ANSI lines.
	out io.Writer
	// space is the Space name or ID shown in the header.
	space string
	// start is when the backup run started.
	start time.Time
	// now returns the current time; defaults to time.Now.
	now func() time.Time
	// lines is the number of lines written in the previous frame.
	lines int
	// frame counts rendered updates to advance the spinner.
	frame int
	// lastProgress retains the newest copying progress for the settled summary.
	lastProgress *account_settings.SpaceBackupProgress
}

// newBackupProgressDisplay creates a live progress display for space writing to out.
func newBackupProgressDisplay(out io.Writer, space string, now func() time.Time) *backupProgressDisplay {
	if now == nil {
		now = time.Now
	}
	return &backupProgressDisplay{
		out:   out,
		space: space,
		start: now(),
		now:   now,
	}
}

// Update renders one streamed SpaceBackupState, redrawing over the previous frame.
func (d *backupProgressDisplay) Update(state *account_settings.SpaceBackupState) error {
	// Remember the latest copying progress so the settled summary keeps its stats.
	if p := state.GetCopying(); p != nil {
		d.lastProgress = p
	} else if inc := state.GetIncomplete(); inc != nil && inc.GetProgress().SizeVT() > 0 {
		d.lastProgress = inc.GetProgress()
	}

	// Build and write the frame, moving the cursor back over any prior frame.
	lines := d.buildLines(state)
	var sb strings.Builder
	if d.lines > 0 {
		sb.WriteString("\r\x1b[" + strconv.Itoa(d.lines) + "A\x1b[J")
	}
	for _, line := range lines {
		sb.WriteString(line)
		sb.WriteString("\x1b[K\n")
	}
	if _, err := io.WriteString(d.out, sb.String()); err != nil {
		return err
	}
	d.lines = len(lines)
	d.frame++
	return nil
}

// buildLines formats the rclone-style status lines for state.
func (d *backupProgressDisplay) buildLines(state *account_settings.SpaceBackupState) []string {
	// Format the header line for copying, settled success, or settled error.
	elapsed := max(d.now().Sub(d.start), 0)
	spin := backupSpinnerFrames[d.frame%len(backupSpinnerFrames)]
	var lines []string
	switch {
	case state.GetCopying().GetQueued():
		return []string{"\x1b[1;36m" + spin + " Waiting for another backup to finish\x1b[0m"}
	case state.GetCopying() != nil:
		lines = append(lines, "\x1b[1;36m"+spin+" Backing up "+d.space+" to Google Drive...\x1b[0m")
	case state.GetUpToDate() != nil:
		header := "\x1b[1;32m✓ Up to date:\x1b[0m " + state.GetUpToDate().GetKey()
		if d.lastProgress == nil {
			header += " \x1b[2m(" + formatBackupDuration(elapsed) + ")\x1b[0m"
			return []string{header}
		}
		lines = append(lines, header)
	default:
		lines = append(lines, "\x1b[1;31m✗ "+spaceBackupStateText(state)+"\x1b[0m")
	}

	// Append transfer, pack, proven, hole, and elapsed lines when progress exists.
	if p := d.lastProgress; p != nil {
		lines = append(lines, d.progressLines(p, elapsed, state.GetCopying() != nil)...)
	} else {
		lines = append(lines, "\x1b[2mElapsed time:\x1b[0m  "+formatBackupDuration(elapsed))
	}
	return lines
}

// progressLines formats the rclone-inspired metric rows for p at elapsed.
func (d *backupProgressDisplay) progressLines(p *account_settings.SpaceBackupProgress, elapsed time.Duration, active bool) []string {
	// Compute throughput from written bytes over elapsed wall time.
	rate := formatBackupRate(p.GetWrittenBytes(), elapsed)
	transferred := formatBackupBytes(p.GetWrittenBytes())
	if active && p.GetReadBytes() > 0 {
		transferred += " \x1b[2m/\x1b[0m " + formatBackupBytes(p.GetReadBytes()) + " read"
	}
	transferred += " \x1b[2m(" + rate + ")\x1b[0m"

	// Build pack and block counts.
	packDetail := formatBackupCount(p.GetWritten()) + " blocks written"
	if p.GetHeld() > 0 {
		packDetail += ", " + formatBackupCount(p.GetHeld()) + " already in Drive"
	}
	lines := []string{
		"\x1b[2mTransferred:\x1b[0m   " + transferred,
		"\x1b[2mPacks:\x1b[0m         " + formatBackupCount(p.GetPacks()) + " uploaded \x1b[2m(" + packDetail + ")\x1b[0m",
		"\x1b[2mProven:\x1b[0m        " + formatBackupCount(p.GetProven()) + " blocks",
	}

	// Show holes only when any block failed to copy.
	if holes := formatBackupHoles(p.GetHoles()); holes != "" {
		lines = append(lines, "\x1b[33mHoles:\x1b[0m         "+holes)
	}
	lines = append(lines, "\x1b[2mElapsed time:\x1b[0m  "+formatBackupDuration(elapsed))
	return lines
}

// formatBackupBytes formats n using binary IEC units (B, KiB, MiB, GiB, TiB).
func formatBackupBytes(n uint64) string {
	// Keep small byte counts exact without decimals.
	const unit = 1024
	if n < unit {
		return strconv.FormatUint(n, 10) + " B"
	}

	// Scale to the largest binary unit with two decimal places.
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	val := float64(n) / unit
	idx := 0
	for val >= unit && idx+1 < len(units) {
		val /= unit
		idx++
	}
	return strconv.FormatFloat(val, 'f', 2, 64) + " " + units[idx]
}

// formatBackupRate formats bytes transferred per second over elapsed.
func formatBackupRate(bytes uint64, elapsed time.Duration) string {
	if bytes == 0 || elapsed <= 0 {
		return "0 B/s"
	}
	perSec := uint64(float64(bytes) / elapsed.Seconds())
	return formatBackupBytes(perSec) + "/s"
}

// formatBackupCount formats an integer with comma thousands separators.
func formatBackupCount(n uint64) string {
	// Return small counts without separators.
	raw := strconv.FormatUint(n, 10)
	if len(raw) <= 3 {
		return raw
	}

	// Insert a comma before every group of three digits.
	var sb strings.Builder
	rem := len(raw) % 3
	if rem > 0 {
		sb.WriteString(raw[:rem])
	}
	for i := rem; i < len(raw); i += 3 {
		if sb.Len() > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(raw[i : i+3])
	}
	return sb.String()
}

// formatBackupDuration formats d in compact rclone-style units (e.g. 4.2s, 1m 9s).
func formatBackupDuration(d time.Duration) string {
	// Show tenths of a second for runs under one minute.
	if d < time.Minute {
		return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + "s"
	}

	// Break longer runs into whole hours, minutes, and seconds.
	totalSecs := int64(d / time.Second)
	hours := totalSecs / 3600
	mins := (totalSecs % 3600) / 60
	secs := totalSecs % 60
	if hours > 0 {
		return strconv.FormatInt(hours, 10) + "h " + strconv.FormatInt(mins, 10) + "m " + strconv.FormatInt(secs, 10) + "s"
	}
	return strconv.FormatInt(mins, 10) + "m " + strconv.FormatInt(secs, 10) + "s"
}

// formatBackupHoles formats a non-empty holes map in deterministic key order.
func formatBackupHoles(holes map[string]uint64) string {
	// Collect non-zero hole reasons and compute the total count.
	if len(holes) == 0 {
		return ""
	}
	keys := make([]string, 0, len(holes))
	var total uint64
	for k, v := range holes {
		if v == 0 {
			continue
		}
		keys = append(keys, k)
		total += v
	}
	if total == 0 {
		return ""
	}

	// Sort reasons alphabetically and format the combined breakdown.
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+": "+formatBackupCount(holes[k]))
	}
	return formatBackupCount(total) + " (" + strings.Join(parts, ", ") + ")"
}
