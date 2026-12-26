package provider_local

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/sirupsen/logrus"
)

// watchExposedKey replaces the key of a local Space while a removed reader may
// hold it. A removal on this device replaces the key in the same write, so
// this serves the rest: a removal that could not, one a merge or an older
// build brought, and one from before the mount.
//
// It looks again each time a Session of the account becomes ready, since a
// config that Session signed leaves the key to this device, and a Space may
// mount before the Session does. It returns when ctx ends.
func (s *SharedObject) watchExposedKey(ctx context.Context, le *logrus.Entry) error {
	for {
		// Take the wait before the look that reads the ready Sessions.
		ready := s.tkr.a.getSessionReadyWait()
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- s.watchKeyInputs(runCtx, le) }()

		// Look again with the new Session, or end with the watch.
		select {
		case <-ready:
			stop()
			<-done
		case err := <-done:
			stop()
			return err
		}
	}
}

// watchKeyInputs looks once at each config head and key epoch list. A rotation
// that fails parks until one of them changes, since the same input would fail
// the same way: another owner issues the key, the epoch list is full, or a
// reader's key does not seal. It returns when ctx ends.
func (s *SharedObject) watchKeyInputs(ctx context.Context, le *logrus.Entry) error {
	// Follow the committed host state.
	states, release, err := s.soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		return err
	}
	defer release()

	// Skip the states that change neither the config nor the key epochs.
	type input struct {
		head   string
		epoch  uint64
		epochs int
	}
	var state *sobject.SOState
	var checked input
	for {
		state, err = states.WaitValueChange(ctx, state, nil)
		if err != nil {
			return err
		}
		next := input{
			head:   string(state.GetConfig().GetConfigChainHash()),
			epoch:  state.CurrentKeyEpoch().GetEpoch(),
			epochs: len(state.GetKeyEpochs()),
		}
		if next == checked {
			continue
		}
		checked = next
		if err := s.replaceExposedKey(ctx, le, state); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			le.WithError(err).Warn("space keeps a key that a removed reader may hold")
		}
	}
}

// replaceExposedKey rotates the key of state unless the retained records show
// that no removed reader holds it. A device that may not issue the epoch
// reports only a proven exposure, which holds its writes.
func (s *SharedObject) replaceExposedKey(ctx context.Context, le *logrus.Entry, state *sobject.SOState) error {
	// Leave a key alone that only current readers hold.
	exposure, err := s.soHost.KeyExposure(ctx, state)
	if err != nil || exposure == sobject.SOKeyFresh {
		return err
	}

	// Issue the next key, or leave an unproven one to its issuer.
	epoch, err := s.RotateKeyEpoch(ctx)
	if exposure != sobject.SOKeyExposed && (errors.Is(err, sobject.ErrNotOwner) || errors.Is(err, sobject.ErrKeyRotationShared)) {
		return nil
	}
	if err != nil {
		return err
	}
	le.WithField("key-epoch", epoch.GetEpoch()).Info("replaced the space key after a removal")
	return nil
}
