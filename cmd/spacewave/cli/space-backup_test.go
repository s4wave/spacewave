//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
)

// fakeSpaceBackups is a daemon's backup registry the space backup commands
// talk to, holding one backup of Space "s1" named "docs".
type fakeSpaceBackups struct {
	// list is the registry's backups.
	list *account_settings.SpaceBackupList
	// sets records each saved configuration.
	sets []*account_settings.SpaceBackup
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
	}
}

// runSpaceBackupCLI runs one space backup command line against the registry
// and returns its text output.
func runSpaceBackupCLI(t *testing.T, f *fakeSpaceBackups, args ...string) (string, error) {
	// Build the command with the registry in place of the daemon.
	t.Helper()
	var out bytes.Buffer
	ba := &spaceBackupArgs{out: &out}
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

// TestSpaceBackupSetRejectsFlags refuses a set with no change, a bad
// switch or a bad interval before saving anything.
func TestSpaceBackupSetRejectsFlags(t *testing.T) {
	// Each bad command line fails without saving.
	f := &fakeSpaceBackups{list: &account_settings.SpaceBackupList{}}
	for _, args := range [][]string{
		{"set", "docs"},
		{"set", "--auto=maybe", "docs"},
		{"set", "--interval=1500ms", "docs"},
		{"set", "--interval=0s", "docs"},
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
