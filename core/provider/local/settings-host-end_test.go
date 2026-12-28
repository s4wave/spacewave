package provider_local

import (
	"context"
	"testing"
	"time"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/db/block"
)

// TestPlacedStoreKeepsQueueAcrossSettingsRestart restarts the account settings
// under a placed store that holds a write for upload. The store keeps the
// write's marker and the record of its completed backfill, so it does not report
// the write as uploaded, and it still follows a later change of the settings.
func TestPlacedStoreKeepsQueueAcrossSettingsRestart(t *testing.T) {
	// Bound the restarts.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Hold writes for an hour, and queue one.
	p := setupPlacedStore(ctx, t)
	p.place(ctx, t, &account_settings.BlockStoreCache{SettleSeconds: 3600, SkipBackfill: true})
	bs := p.waitUpload(ctx, t, func(status UploadStatus) bool {
		return status.Policy.Settle == time.Hour && status.Pending == 0
	})
	if _, _, err := bs.PutBlock(ctx, []byte("held block"), &block.PutOpts{RefsKnown: true}); err != nil {
		t.Fatal(err)
	}
	ref, err := p.acc.GetAccountSettingsRef(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Restart the settings, then change them, so the store has read the new
	// mount once it shows the change.
	for i := range 3 {
		p.acc.restartSharedObject(ref.GetProviderResourceRef().GetId(), nil)
		p.place(ctx, t, &account_settings.BlockStoreCache{SettleSeconds: uint32(7200 + i), SkipBackfill: true}) //nolint:gosec // small.
		now := p.waitUpload(ctx, t, func(status UploadStatus) bool {
			if !status.Enabled || status.Pending != 1 || status.Target != p.backendID {
				t.Fatalf("restart %d changed the upload queue: %+v", i, status.Status)
			}
			return status.Policy.Settle == time.Duration(7200+i)*time.Second
		})
		if now != bs {
			t.Fatal("the settings restart remounted the store")
		}
		if uploaded, err := now.UploadedBefore(ctx, time.Now()); err != nil || uploaded {
			t.Fatalf("restart %d: the held write counts as uploaded: %v, %v", i, uploaded, err)
		}
	}
}
