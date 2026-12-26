//go:build !js

package spacewave_cli

import (
	"context"
	"net/url"
	"strings"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/client"
	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/go-git/go-git/v6/storage"
	"github.com/go-git/go-git/v6/storage/memory"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/world"
)

// ErrStoredLocalRemoteRefused is returned when a fetch without --remote-url
// resolves to a local path or file URL stored in the Space repository.
var ErrStoredLocalRemoteRefused = errors.New("refusing stored local git remote; pass --remote-url to fetch from a local path")

// ErrStoredSSHRemoteRefused is returned when a fetch without --remote-url
// resolves to an SSH remote stored in the Space repository.
var ErrStoredSSHRemoteRefused = errors.New("refusing stored ssh git remote; pass --remote-url to fetch over ssh")

type refusedLocalLoader struct{}

func (refusedLocalLoader) Load(*url.URL) (storage.Storer, error) {
	return nil, ErrStoredLocalRemoteRefused
}

var _ transport.Loader = refusedLocalLoader{}

type refusedSSHTransport struct{}

func (refusedSSHTransport) Handshake(context.Context, *transport.Request) (transport.Session, error) {
	return nil, ErrStoredSSHRemoteRefused
}

var _ transport.Transport = refusedSSHTransport{}

// fetchGitRepoToWorld fetches updates on the caller device into a staged copy
// of objectKey and publishes the new repository root back to engine.
//
// When fetchOpts.RemoteUrl is empty, stored local and SSH remotes in the Space
// repository are refused so another Space writer cannot read host files or use
// the caller's SSH agent.
func fetchGitRepoToWorld(
	ctx context.Context,
	engine world.Engine,
	objectKey string,
	fetchOpts *git_block.FetchOpts,
) error {
	// Read the current repository root and revision before staging.
	var prevRef *bucket.ObjectRef
	var prevRev uint64
	if err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		obj, err := world.MustGetObject(ctx, ws, objectKey)
		if err != nil {
			return err
		}
		defer world.ReleaseObjectState(obj)
		prevRef, prevRev, err = obj.GetRootRef(ctx)
		return err
	}); err != nil {
		return err
	}

	// Build fetch options, refusing stored local and SSH remotes unless the
	// caller explicitly passed --remote-url.
	fetchArgs := fetchOpts.BuildFetchOpts()
	if strings.TrimSpace(fetchOpts.GetRemoteUrl()) == "" {
		fetchArgs.ClientOptions = append(
			fetchArgs.ClientOptions,
			client.WithLoader(refusedLocalLoader{}),
			client.WithTransport("ssh", refusedSSHTransport{}),
		)
	}

	// Stage the fetch on the caller device until the publishing transaction commits.
	stage, err := engine.StageWorldState(ctx)
	if err != nil {
		return err
	}
	defer stage.Release()

	nextRef, err := git_world.AccessRepo(
		ctx,
		stage.AccessWorldState,
		prevRef,
		&memory.IndexStorage{},
		nil,
		nil,
		func(repo *git.Repository) error {
			err := repo.FetchContext(ctx, fetchArgs)
			if errors.Is(err, git.NoErrAlreadyUpToDate) {
				return nil
			}
			return err
		},
	)
	if err != nil {
		return err
	}
	if nextRef.EqualsRef(prevRef) {
		return nil
	}

	// Publish the fetched repository root onto the exact root and revision read.
	return world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := world.MustGetObject(ctx, ws, objectKey)
		if err != nil {
			return err
		}
		defer world.ReleaseObjectState(obj)
		curRef, curRev, err := obj.GetRootRef(ctx)
		if err != nil {
			return err
		}
		if curRev != prevRev || !curRef.EqualsRef(prevRef) {
			return errors.Errorf("repository %s changed during fetch; retry", objectKey)
		}
		_, err = obj.SetRootRef(ctx, nextRef, world.ObjectRootExpectation(prevRef))
		return err
	})
}
