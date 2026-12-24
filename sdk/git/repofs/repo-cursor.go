package repofs

import (
	"context"

	git_unixfs "github.com/s4wave/spacewave/db/git/unixfs"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/world"
)

// OpenRepoFSCursor opens a repo filesystem cursor for a git/repo object. ctx
// must outlive the cursor.
func OpenRepoFSCursor(
	ctx context.Context,
	ws world.WorldState,
	objectKey string,
	write bool,
) (unixfs.FSCursor, error) {
	// Acquire the repository object state for the cursor lifetime.
	objState, err := world.MustGetObject(ctx, ws, objectKey)
	if err != nil {
		return nil, err
	}

	// Release both when opening fails or the cursor ends.
	eng := NewEngine(ctx, ws, objState)
	release := func() {
		eng.Close()
		world.ReleaseObjectState(objState)
	}

	// Open the repository transaction with the requested write capability.
	tx, err := eng.NewTransaction(ctx, write)
	if err != nil {
		release()
		return nil, err
	}

	// The cursor observes repository changes and owns the transaction.
	return git_unixfs.NewDotGitFSCursorWithOptions(
		tx,
		"",
		git_unixfs.WithDotGitChangeSource(eng),
		git_unixfs.WithDotGitWritable(write),
		git_unixfs.WithDotGitReleaseFn(func() {
			tx.Discard()
			release()
		}),
	), nil
}
