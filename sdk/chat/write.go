package spacewave_chat

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

// errNothingToCommit ends a write that changed nothing without a commit.
var errNothingToCommit = errors.New("chat write changed nothing")

// write runs cb in a write transaction as the bound author, and commits it when
// cb returns true. Another writer, or a removed member's key replacement, can
// move the World while cb runs: cb then runs again on the new World, so it must
// build its result from scratch. An error after an unknown commit outcome never
// reruns. The transaction is released when write returns.
func (r *ChatResource) write(ctx context.Context, cb func(ctx context.Context, ws world.WorldState) (bool, error)) error {
	// Require authenticated write authority.
	if r.engine == nil {
		return errors.New("chat resource is read-only")
	}
	if r.localPeerID == "" || r.personID == "" {
		return ErrChatAuthorIdentityRequired
	}

	// Rerun a superseded attempt within the World's write budget.
	err := world.ExecTransaction(world.WithOperationPerson(ctx, r.personID), r.engine, true, func(ctx context.Context, ws world.WorldState) error {
		commit, err := cb(ctx, ws)
		if err == nil && !commit {
			err = errNothingToCommit
		}
		return err
	})
	if errors.Is(err, errNothingToCommit) {
		return nil
	}
	return err
}
