package resource_session

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/provider/accountsettings"
	"github.com/s4wave/spacewave/core/session"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// SetDisplayName updates the account's friendly display name in AccountSettings
// and copies it onto every registered Session of this account.
func (r *SessionResource) SetDisplayName(
	ctx context.Context,
	req *s4wave_session.SetDisplayNameRequest,
) (*s4wave_session.SetDisplayNameResponse, error) {
	// Resolve the account's shared AccountSettings store.
	storeProv, ok := r.session.GetProviderAccount().(accountsettings.StoreProvider)
	if !ok || storeProv == nil || storeProv.GetAccountSettingsStore() == nil {
		return nil, errors.New("account settings store unavailable")
	}

	// Normalize whitespace and commit the display-name operation.
	displayName := strings.Join(strings.Fields(req.GetDisplayName()), " ")
	op := &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_UpdateDisplayName{
			UpdateDisplayName: &account_settings.UpdateDisplayNameOp{
				DisplayName: displayName,
			},
		},
	}
	if _, err := storeProv.GetAccountSettingsStore().Commit(ctx, op); err != nil {
		return nil, errors.Wrap(err, "update display name")
	}

	// Copy the display name onto every registered Session of this account.
	if err := r.syncAccountDisplayName(ctx, displayName); err != nil {
		return nil, err
	}
	return &s4wave_session.SetDisplayNameResponse{}, nil
}

// WatchDisplayName streams the account's friendly display name from
// AccountSettings whenever it changes.
func (r *SessionResource) WatchDisplayName(
	req *s4wave_session.WatchDisplayNameRequest,
	strm s4wave_session.SRPCSessionResourceService_WatchDisplayNameStream,
) error {
	// Resolve the account's shared AccountSettings store.
	storeProv, ok := r.session.GetProviderAccount().(accountsettings.StoreProvider)
	if !ok || storeProv == nil || storeProv.GetAccountSettingsStore() == nil {
		return errors.New("account settings store unavailable")
	}

	// Stream the display name whenever AccountSettings changes materially.
	var prev *s4wave_session.WatchDisplayNameResponse
	return storeProv.GetAccountSettingsStore().Watch(
		strm.Context(),
		func(settings *account_settings.AccountSettings, _ uint64) error {
			// Build the response and send only when the display name changes.
			resp := &s4wave_session.WatchDisplayNameResponse{
				DisplayName: settings.GetDisplayName(),
			}
			if prev != nil && resp.EqualVT(prev) {
				return nil
			}
			if err := strm.Send(resp); err != nil {
				return err
			}
			prev = resp
			return nil
		},
	)
}

// syncAccountDisplayName copies displayName onto every Session registered for
// this provider account without overwriting its ProviderDisplayName.
func (r *SessionResource) syncAccountDisplayName(ctx context.Context, displayName string) error {
	// Look up the Session controller and list registered Sessions.
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, r.b, "", false, nil)
	if err != nil {
		return err
	}
	defer sessionCtrlRef.Release()
	sessions, err := sessionCtrl.ListSessions(ctx)
	if err != nil {
		return err
	}

	// Update DisplayName on every Session belonging to this provider account.
	providerRef := r.session.GetSessionRef().GetProviderResourceRef()
	for _, entry := range sessions {
		ref := entry.GetSessionRef().GetProviderResourceRef()
		if ref.GetProviderId() != providerRef.GetProviderId() ||
			ref.GetProviderAccountId() != providerRef.GetProviderAccountId() {
			continue
		}
		meta, err := sessionCtrl.GetSessionMetadata(ctx, entry.GetSessionIndex())
		if err != nil {
			return err
		}
		if meta == nil {
			meta = &session.SessionMetadata{}
		}
		meta.DisplayName = displayName
		if meta.ProviderDisplayName == "" {
			if ref.GetProviderId() == "local" {
				meta.ProviderDisplayName = "Local"
			} else {
				meta.ProviderDisplayName = "Cloud"
			}
		}
		meta.ProviderId = providerRef.GetProviderId()
		meta.ProviderAccountId = providerRef.GetProviderAccountId()
		if err := sessionCtrl.UpdateSessionMetadata(ctx, entry.GetSessionRef(), meta); err != nil {
			return err
		}
	}
	return nil
}
