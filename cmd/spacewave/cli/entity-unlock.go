//go:build !js

package spacewave_cli

import (
	"context"
	"os"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	s4wave_account "github.com/s4wave/spacewave/sdk/account"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// mountWithEntityUnlock runs mount, the one mount path of every CLI command
// that opens a Space. A session on a new device opens a cloud Space only after
// it self-enrolls, which needs the account's entity key. When the daemon
// reports that key locked, mountWithEntityUnlock asks for the account
// credential the way account changes do, unlocks the key in the daemon, and
// runs mount once more. The daemon then keeps the key while the session stays
// signed in, so later commands do not ask again.
func (c *sdkClient) mountWithEntityUnlock(
	ctx context.Context,
	openSession func() (*s4wave_session.Session, func(), error),
	mount func() error,
) error {
	// Mount, and stop unless the daemon needs the entity credential.
	err := mount()
	if !isRecoveryCredentialRequired(err) {
		return err
	}

	// Unlock the session's entity key, then mount once more.
	sess, release, err := openSession()
	if err != nil {
		return err
	}
	err = c.unlockSessionEntityKey(ctx, sess)
	release()
	if err != nil {
		return err
	}
	return mount()
}

// unlockSessionEntityKey asks for the credential of the session's account and
// unlocks the account's entity key in the daemon.
func (c *sdkClient) unlockSessionEntityKey(ctx context.Context, sess *s4wave_session.Session) error {
	// Access the account the session signs in to.
	info, err := sess.GetSessionInfo(ctx)
	if err != nil {
		return errors.Wrap(err, "get session info")
	}
	ref := info.GetSessionRef().GetProviderResourceRef()
	acct, cleanup, err := c.accessAccount(ctx, ref.GetProviderId(), ref.GetProviderAccountId())
	if err != nil {
		return err
	}
	defer cleanup()

	// Ask for the credential. None means the key unlocked meanwhile.
	os.Stderr.WriteString("This device needs to confirm your account to access encrypted account data.\n")
	cred, err := resolveCredential(ctx, sess, acct, "")
	if err != nil || cred == nil {
		return err
	}
	_, err = acct.UnlockEntityKeypair(ctx, &s4wave_account.UnlockEntityKeypairRequest{Credential: cred})
	return errors.Wrap(err, "unlock entity keypair")
}

// isRecoveryCredentialRequired reports whether err indicates the daemon needs
// an unlocked entity keypair to self-enroll into an encrypted SharedObject.
func isRecoveryCredentialRequired(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, sobject.ErrSharedObjectRecoveryCredentialRequired) ||
		strings.Contains(err.Error(), sobject.ErrSharedObjectRecoveryCredentialRequired.Error())
}
