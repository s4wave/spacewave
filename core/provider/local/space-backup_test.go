package provider_local

import (
	"context"
	"testing"
	"time"

	"github.com/pkg/errors"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
)

// TestSpaceBackupRunJoinsAndSettles checks that a second request joins the
// running pass, that RunSpaceBackup follows it until it settles, and that the
// settled state is saved and listed.
func TestSpaceBackupRunJoinsAndSettles(t *testing.T) {
	// Scope the account's lifecycle to the test.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Build an account whose one backup runs a pass the test releases.
	release := make(chan struct{})
	passes := make(chan struct{}, 4)
	run := func(ctx context.Context, conf *account_settings.SpaceBackup, progress func(*account_settings.SpaceBackupProgress)) *account_settings.SpaceBackupState {
		passes <- struct{}{}
		progress(&account_settings.SpaceBackupProgress{Read: 1})
		select {
		case <-release:
		case <-ctx.Done():
		}
		info := &account_settings.SpaceBackupIndexInfo{Key: "snapshots/1", Seqno: 1}
		return &account_settings.SpaceBackupState{NewestIndex: info, State: &account_settings.SpaceBackupState_UpToDate{UpToDate: info}}
	}
	saved := make(chan *account_settings.SpaceBackupState, 4)
	save := func(_ context.Context, state *account_settings.SpaceBackupState) error {
		saved <- state
		return nil
	}
	a := &ProviderAccount{lifecycleCtx: ctx, backups: make(map[string]*spaceBackup)}
	conf := &account_settings.SpaceBackup{Id: "b", SpaceId: "s", StorageBackendId: "d"}
	b := newSpaceBackup(conf, nil, run, save, a.notifySpaceBackups)
	a.backups["b"] = b
	b.runs.SetContext(ctx, false)

	// Start the pass and join it with a second request.
	seq := b.request()
	<-passes
	if joined := b.request(); joined != seq {
		t.Fatalf("second request started pass %d, want to join %d", joined, seq)
	}

	// Follow the pass until it settles, after the test releases it.
	var states []*account_settings.SpaceBackupState
	done := make(chan error, 1)
	go func() {
		done <- a.RunSpaceBackup(ctx, "b", func(state *account_settings.SpaceBackupState) error {
			states = append(states, state)
			if len(states) == 1 {
				close(release)
			}
			return nil
		})
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	last := states[len(states)-1]
	if last.GetUpToDate().GetKey() != "snapshots/1" || last.GetRunSequence() != seq {
		t.Fatalf("settled state %v", last)
	}
	if got := <-saved; !got.EqualVT(last) {
		t.Fatalf("saved %v, want %v", got, last)
	}
	if len(passes) != 0 {
		t.Fatalf("%d extra passes ran", len(passes))
	}

	// List the settled backup.
	listed := make(chan *account_settings.SpaceBackupList, 1)
	lctx, lcancel := context.WithCancel(ctx)
	defer lcancel()
	go func() {
		_ = a.WatchSpaceBackups(lctx, func(list *account_settings.SpaceBackupList) error {
			listed <- list
			lcancel()
			return nil
		})
	}()
	list := <-listed
	if len(list.GetBackups()) != 1 || !list.GetBackups()[0].EqualVT(last) {
		t.Fatalf("listed %v", list)
	}
}

// TestBackupFailureStates checks the settled state of each Drive error.
func TestBackupFailureStates(t *testing.T) {
	// Map each error, wrapped as the client returns it.
	wrap := func(err error) error { return errors.Wrap(err, "upload pack") }
	if backupFailure(wrap(block_store_gdrive.ErrUploadLimit)).GetWaitingUploadLimit().GetResumeUnixSeconds() <= time.Now().Unix() {
		t.Fatal("upload limit: want a wait with a resume time")
	}
	if backupFailure(wrap(block_store_gdrive.ErrQuotaFull)).GetWaitingQuota() == nil {
		t.Fatal("quota: want a wait for quota")
	}
	if backupFailure(wrap(block_store_gdrive.ErrSignInAgain)).GetWaitingSignIn() == nil {
		t.Fatal("sign-in: want a wait for sign-in")
	}
	if backupFailure(wrap(context.Canceled)).GetFailed().GetMessage() == "" {
		t.Fatal("other: want a failure message")
	}
}
