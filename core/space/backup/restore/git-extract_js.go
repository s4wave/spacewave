//go:build js || wasm

package space_backup_restore

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

// gitRepoTypeID is the World object type ID for git/repo objects.
const gitRepoTypeID = "git/repo"

// restoreGitRepoTx reports that on-disk Git repository extraction is unavailable
// in js/wasm builds.
func restoreGitRepoTx(
	_ context.Context,
	_ world.WorldState,
	_, _ string,
	_ bool,
) error {
	return errors.New("git repository restore is not supported on js/wasm")
}
