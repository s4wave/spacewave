package resource_session

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// WaitTransferDone waits for the transfer goroutine to finish completely
// (including the source account delete of a Merge or Migrate).
func (r *SessionResource) WaitTransferDone(ctx context.Context) error {
	// Wait for the transfer routine to exit, ignoring cancellation after it has stopped.
	r.transferMgr.mtx.Lock()
	rc := r.transferMgr.rc
	r.transferMgr.mtx.Unlock()
	if rc == nil {
		return nil
	}
	if err := rc.WaitExited(ctx, true, nil); err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

// DeleteProviderAccount exposes deleteProviderAccount to the external tests.
func DeleteProviderAccount(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	sessCtrl session.SessionController,
	providerID, accountID, objectStoreID string,
	vol volume.Volume,
) error {
	return deleteProviderAccount(ctx, le, b, sessCtrl, providerID, accountID, objectStoreID, vol)
}
