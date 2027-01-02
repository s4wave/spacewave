//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
)

// fakeSpaceBackupStream replays a slice of SpaceBackupState messages.
type fakeSpaceBackupStream struct {
	// states are the remaining states to return.
	states []*account_settings.SpaceBackupState
}

// Recv returns the next state or io.EOF when exhausted.
func (s *fakeSpaceBackupStream) Recv() (*account_settings.SpaceBackupState, error) {
	if len(s.states) == 0 {
		return nil, io.EOF
	}
	next := s.states[0]
	s.states = s.states[1:]
	return next, nil
}

// Close is a no-op for the in-memory stream.
func (s *fakeSpaceBackupStream) Close() error {
	return nil
}

// fakeSpaceBackups is a daemon's backup registry the space backup commands
// talk to, holding one backup of Space "s1" named "docs".
type fakeSpaceBackups struct {
	// list is the registry's backups.
	list *account_settings.SpaceBackupList
	// sets records each saved configuration.
	sets []*account_settings.SpaceBackup
	// runStates are streamed by runBackup.
	runStates []*account_settings.SpaceBackupState
}

// calls returns the session calls answered by the registry.
func (f *fakeSpaceBackups) calls() spaceBackupCalls {
	return spaceBackupCalls{
		resolveSpace: func(_ context.Context, space string) (string, error) {
			if space == "docs" || space == "s1" {
				return "s1", nil
			}
			return "", errors.Errorf("no Space %q", space)
		},
		listBackups: func(context.Context) (*account_settings.SpaceBackupList, error) {
			return f.list.CloneVT(), nil
		},
		setBackup: func(_ context.Context, conf *account_settings.SpaceBackup) (*account_settings.SpaceBackup, error) {
			// Record the configuration and show it in the backup's state.
			f.sets = append(f.sets, conf.CloneVT())
			for _, state := range f.list.GetBackups() {
				if state.GetBackup().GetId() == conf.GetId() {
					state.Backup = conf.CloneVT()
					return conf.CloneVT(), nil
				}
			}
			return nil, errors.Errorf("no backup %q", conf.GetId())
		},
		runBackup: func(_ context.Context, _ string) (spaceBackupStream, error) {
			return &fakeSpaceBackupStream{states: f.runStates}, nil
		},
	}
}

// runSpaceBackupCLI runs one space backup command line against the registry
// and returns its text output.
func runSpaceBackupCLI(t *testing.T, f *fakeSpaceBackups, args ...string) (string, error) {
	return runSpaceBackupCLIWithTTY(t, f, false, nil, args...)
}

// runSpaceBackupCLIWithTTY runs one space backup command line with explicit
// TTY and clock overrides.
func runSpaceBackupCLIWithTTY(t *testing.T, f *fakeSpaceBackups, tty bool, now func() time.Time, args ...string) (string, error) {
	// Build the command with the registry in place of the daemon.
	t.Helper()
	var out bytes.Buffer
	ba := &spaceBackupArgs{
		out:   &out,
		isTTY: func() bool { return tty },
		now:   now,
	}
	ba.connect = func(c *cli.Context, fn func(ctx context.Context, calls spaceBackupCalls) error) error {
		return fn(c.Context, f.calls())
	}

	// Run it as the space command would.
	app := &cli.App{Name: "spacewave", Commands: []*cli.Command{ba.command()}}
	err := app.RunContext(t.Context(), append([]string{"spacewave", "backup"}, args...))
	return out.String(), err
}

// TestSpaceBackupSetAndStatus turns a backup's automatic switch on with an
// interval, shows both in status, then turns it off keeping the interval.
func TestSpaceBackupSetAndStatus(t *testing.T) {
	// Start with a manual backup.
	f := &fakeSpaceBackups{list: &account_settings.SpaceBackupList{Backups: []*account_settings.SpaceBackupState{{
		Backup: &account_settings.SpaceBackup{Id: "b1", SpaceId: "s1", StorageBackendId: "d1"},
		State:  &account_settings.SpaceBackupState_Idle{Idle: &account_settings.SpaceBackupIdle{}},
	}}}}
	out, err := runSpaceBackupCLI(t, f, "status", "docs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "AUTO") || !strings.Contains(out, "INTERVAL") || !strings.Contains(out, "off") || !strings.Contains(out, "none") {
		t.Fatalf("status of a manual backup: %q", out)
	}

	// Turn it on with a 30 minute interval.
	out, err = runSpaceBackupCLI(t, f, "set", "--auto=on", "--interval=30m", "docs")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.sets[len(f.sets)-1]; !got.GetAutomatic() || got.GetMinIntervalSeconds() != 1800 || got.GetId() != "b1" || got.GetStorageBackendId() != "d1" {
		t.Fatalf("saved %v", got)
	}
	if !strings.Contains(out, "Backup b1: automatic on, minimum interval 30m0s") {
		t.Fatalf("set output %q", out)
	}

	// Status shows the switch and the interval.
	out, err = runSpaceBackupCLI(t, f, "status")
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) != 2 || !strings.Contains(lines[1], " on ") || !strings.Contains(lines[1], "30m0s") {
		t.Fatalf("status after set: %q", out)
	}

	// Turning it off keeps the interval.
	if _, err := runSpaceBackupCLI(t, f, "set", "--auto=off", "docs"); err != nil {
		t.Fatal(err)
	}
	if got := f.sets[len(f.sets)-1]; got.GetAutomatic() || got.GetMinIntervalSeconds() != 1800 {
		t.Fatalf("saved %v", got)
	}
}

// TestSpaceBackupSetAtAndStatus sets, combines and clears the --at daily time
// of day and checks both set confirmation and status output.
func TestSpaceBackupSetAtAndStatus(t *testing.T) {
	// Start with a manual backup.
	f := &fakeSpaceBackups{list: &account_settings.SpaceBackupList{Backups: []*account_settings.SpaceBackupState{{
		Backup: &account_settings.SpaceBackup{Id: "b1", SpaceId: "s1", StorageBackendId: "d1"},
		State:  &account_settings.SpaceBackupState_Idle{Idle: &account_settings.SpaceBackupIdle{}},
	}}}}

	// Set --auto=on --at=2:00 and verify canonical HH:MM and daily @ 02:00 output.
	out, err := runSpaceBackupCLI(t, f, "set", "--auto=on", "--at=2:00", "docs")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.sets[len(f.sets)-1]; !got.GetAutomatic() || got.GetScheduleTimeOfDay() != "02:00" || got.GetMinIntervalSeconds() != 0 {
		t.Fatalf("saved %v", got)
	}
	if !strings.Contains(out, "Backup b1: automatic on, schedule daily @ 02:00") {
		t.Fatalf("set output %q", out)
	}
	out, err = runSpaceBackupCLI(t, f, "status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "daily @ 02:00") {
		t.Fatalf("status after --at: %q", out)
	}

	// Combine with --interval=24h and verify both appear in set and status.
	out, err = runSpaceBackupCLI(t, f, "set", "--interval=24h", "docs")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.sets[len(f.sets)-1]; got.GetScheduleTimeOfDay() != "02:00" || got.GetMinIntervalSeconds() != 86400 {
		t.Fatalf("saved %v", got)
	}
	if !strings.Contains(out, "Backup b1: automatic on, schedule 24h0m0s @ 02:00") {
		t.Fatalf("set output %q", out)
	}
	out, err = runSpaceBackupCLI(t, f, "status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "24h0m0s @ 02:00") {
		t.Fatalf("status with interval and --at: %q", out)
	}

	// Clear with --at=off and verify the interval stays.
	out, err = runSpaceBackupCLI(t, f, "set", "--at=off", "docs")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.sets[len(f.sets)-1]; got.GetScheduleTimeOfDay() != "" || got.GetMinIntervalSeconds() != 86400 {
		t.Fatalf("saved %v", got)
	}
	if !strings.Contains(out, "Backup b1: automatic on, minimum interval 24h0m0s") {
		t.Fatalf("set output after clear: %q", out)
	}

	// Set again and clear with --at=none.
	if _, err := runSpaceBackupCLI(t, f, "set", "--at=03:30", "docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := runSpaceBackupCLI(t, f, "set", "--at=none", "docs"); err != nil {
		t.Fatal(err)
	}
	if got := f.sets[len(f.sets)-1]; got.GetScheduleTimeOfDay() != "" {
		t.Fatalf("saved after --at=none: %v", got)
	}
}

// TestSpaceBackupSetRejectsFlags refuses a set with no change, a bad
// switch, a bad interval or a bad time of day before saving anything.
func TestSpaceBackupSetRejectsFlags(t *testing.T) {
	// Each bad command line fails without saving.
	f := &fakeSpaceBackups{list: &account_settings.SpaceBackupList{}}
	for _, args := range [][]string{
		{"set", "docs"},
		{"set", "--auto=maybe", "docs"},
		{"set", "--interval=1500ms", "docs"},
		{"set", "--interval=0s", "docs"},
		{"set", "--at=24:00", "docs"},
		{"set", "--at=12:60", "docs"},
		{"set", "--at=2:5", "docs"},
		{"set", "--at=abc", "docs"},
		{"set", "--at=", "docs"},
		{"set", "--auto=on"},
	} {
		if _, err := runSpaceBackupCLI(t, f, args...); err == nil {
			t.Fatalf("%v: want an error", args)
		}
	}
	if len(f.sets) != 0 {
		t.Fatalf("saved %v", f.sets)
	}
}

// TestSpaceBackupRunPrettyAndPlain renders rclone-style ANSI progress by
// default on a TTY, plain line-by-line output with --output plain, and rejects
// unknown --output values.
func TestSpaceBackupRunPrettyAndPlain(t *testing.T) {
	// Build a two-step copying stream followed by an up-to-date snapshot.
	backup := &account_settings.SpaceBackup{Id: "b1", SpaceId: "s1", StorageBackendId: "d1"}
	states := []*account_settings.SpaceBackupState{
		{
			Backup: backup,
			State: &account_settings.SpaceBackupState_Copying{Copying: &account_settings.SpaceBackupProgress{
				Read:         1000,
				ReadBytes:    10 * 1024 * 1024,
				Held:         250,
				Written:      750,
				WrittenBytes: 8 * 1024 * 1024,
				Packs:        2,
				Proven:       1000,
			}},
		},
		{
			Backup: backup,
			State:  &account_settings.SpaceBackupState_UpToDate{UpToDate: &account_settings.SpaceBackupIndexInfo{Key: "snapshots/0001-abc"}},
		},
	}

	// Default on a TTY renders the rclone-style pretty display with rates and units.
	tick := 0
	base := time.Unix(1_700_000_000, 0)
	clock := func() time.Time {
		t := base.Add(time.Duration(tick) * 2 * time.Second)
		tick++
		return t
	}
	f := &fakeSpaceBackups{
		list:      &account_settings.SpaceBackupList{Backups: []*account_settings.SpaceBackupState{{Backup: backup}}},
		runStates: states,
	}
	prettyOut, err := runSpaceBackupCLIWithTTY(t, f, true, clock, "run", "docs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Backing up docs to Google Drive...", "8.00 MiB", "2 uploaded", "250 already in Drive", "1,000 blocks", "✓ Up to date:", "snapshots/0001-abc", "\x1b[5A"} {
		if !strings.Contains(prettyOut, want) {
			t.Fatalf("pretty output missing %q:\n%q", want, prettyOut)
		}
	}

	// --output plain reproduces the legacy one-line-per-state text with no ANSI codes.
	f.runStates = states
	plainOut, err := runSpaceBackupCLIWithTTY(t, f, true, clock, "run", "--output", "plain", "docs")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plainOut, "\x1b[") {
		t.Fatalf("plain output contains ANSI escapes: %q", plainOut)
	}
	for _, want := range []string{"copying: read 1000 blocks, wrote 8388608 bytes in 2 packs", "up to date: snapshots/0001-abc"} {
		if !strings.Contains(plainOut, want) {
			t.Fatalf("plain output missing %q: %q", want, plainOut)
		}
	}

	// Unknown --output values fail before connecting.
	if _, err := runSpaceBackupCLIWithTTY(t, f, true, clock, "run", "--output", "bogus", "docs"); err == nil {
		t.Fatal("expected error for unknown --output value")
	}
}

// TestSpaceBackupQueuedText checks that a pass waiting for another backup says
// so, in the one-line text and the live display.
func TestSpaceBackupQueuedText(t *testing.T) {
	// Render a queued pass both ways.
	state := &account_settings.SpaceBackupState{State: &account_settings.SpaceBackupState_Copying{
		Copying: &account_settings.SpaceBackupProgress{Queued: true},
	}}
	const want = "waiting for another backup to finish"
	if got := spaceBackupStateText(state); got != want {
		t.Fatalf("text %q, want %q", got, want)
	}
	lines := newBackupProgressDisplay(nil, "docs", nil).buildLines(state)
	if len(lines) != 1 || !strings.Contains(strings.ToLower(lines[0]), want) {
		t.Fatalf("display %q, want one line with %q", lines, want)
	}
}
