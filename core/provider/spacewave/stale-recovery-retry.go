package provider_spacewave

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/sirupsen/logrus"
)

// maxStaleRecoveryRetries bounds the retries of a seeded create the cloud
// rejects with 409 stale_recovery_envelopes. Each retry follows a read of the
// current keypairs, so one retry covers a keypair change between the read and
// the create; the second covers a change during the retry. A cloud that keeps
// answering stale gets the error back after these, never a loop.
const maxStaleRecoveryRetries = 2

// retryStaleRecovery runs attempt, a seeded create that seals recovery
// envelopes to the keypairs it reads. When the cloud rejects it with 409
// stale_recovery_envelopes, it calls refresh to read the keypairs from the
// cloud again and runs attempt again, at most maxStaleRecoveryRetries times,
// and returns the last error. Any other error, including another 409 and the
// 400 invalid_recovery_envelopes, returns at once without a retry.
func retryStaleRecovery(
	ctx context.Context,
	le *logrus.Entry,
	refresh func(ctx context.Context) error,
	attempt func(ctx context.Context) error,
) error {
	// Attempt the create, and attempt it again on fresh keypairs while the
	// cloud reports the sealed keypairs stale.
	err := attempt(ctx)
	for retry := 0; retry < maxStaleRecoveryRetries && clouderror.IsStaleRecoveryEnvelopes(err); retry++ {
		// Read the current keypairs from the cloud.
		le.WithError(err).Warn("recovery envelopes are stale, reading the account keypairs again")
		if refreshErr := refresh(ctx); refreshErr != nil {
			return errors.Wrap(refreshErr, "read the account keypairs after stale recovery envelopes")
		}

		// Seal to them and create again.
		err = attempt(ctx)
	}
	return err
}

// refreshAccountKeypairs reads the account state from the cloud, bypassing the
// cached state, and stores it as the cached state, so the next read of the
// account's keypairs sees the keypairs the cloud holds.
func (a *ProviderAccount) refreshAccountKeypairs(ctx context.Context) error {
	// Read the cloud's current state under the current signer.
	var epoch uint64
	var cli *SessionClient
	a.accountBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		epoch = a.state.epoch
		cli = a.sessionClient
	})
	fetched, err := cli.GetAccountState(ctx)
	if err != nil {
		return err
	}
	if a.observeAccountTransition(fetched.GetTransition(), fetched.GetAccountId(), cli.GetPeerID().String()) {
		return errAccountTransitionPending
	}

	// Publish it and replace the startup cache, which a session-only account
	// has none of.
	a.applyFetchedAccountState(epoch, fetched)
	if a.objStore == nil {
		return nil
	}
	if err := a.writeAccountStateCache(ctx, fetched); err != nil {
		a.le.WithError(err).Warn("failed to write account state cache")
	}
	return nil
}
