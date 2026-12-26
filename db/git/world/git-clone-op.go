package git_world

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// ErrRemoteGitOpRefused is returned by GitCloneOp and GitFetchOp during World
// replay. Replaying devices never open host files or remote networks; callers
// clone or fetch on their own device and publish the resulting repository root.
var ErrRemoteGitOpRefused = errors.New("git clone and fetch world operations are refused during replay; run them on the caller device and publish the repository root")

// NewGitCloneOp constructs a new GitCloneOp.
func NewGitCloneOp(op *GitCloneOp) *GitCloneOp {
	return op
}

// Validate checks the clone operation.
func (o *GitCloneOp) Validate() error {
	if o.GetObjectKey() == "" {
		return world.ErrEmptyObjectKey
	}
	if err := o.GetCloneOpts().Validate(); err != nil {
		return errors.Wrap(err, "clone_opts")
	}
	if !o.GetDisableCheckout() {
		if wt := o.GetCreateWorktree(); wt.SizeVT() != 0 {
			if err := wt.Validate(); err != nil {
				return errors.Wrap(err, "create_worktree")
			}
		}
	}
	return nil
}

// ApplyWorldOp refuses the clone operation deterministically so replay never
// touches the replaying device's filesystem or network.
func (o *GitCloneOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	worldHandle world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	return false, world.NewOpRefusedError(ErrRemoteGitOpRefused)
}

// _ is a type assertion
var _ world.Operation = (*GitCloneOp)(nil)
