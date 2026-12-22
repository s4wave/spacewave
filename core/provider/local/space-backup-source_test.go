package provider_local

import (
	"context"
	"testing"
	"time"

	"github.com/pkg/errors"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
)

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
