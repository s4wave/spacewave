//go:build !js && !tinygo

package wizard_resource

import (
	"context"
	"errors"
	"testing"

	s4wave_git "github.com/s4wave/spacewave/core/git"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	git_block "github.com/s4wave/spacewave/db/git/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	wizard "github.com/s4wave/spacewave/sdk/world/wizard"
)

// errPublishStep is the failure injected into one step of a clone publish.
var errPublishStep = errors.New("publish step failed")

// failCommitKey selects the commit as the failing step of a publish.
const failCommitKey = "commit"

// failingPublishEngine opens transactions that fail reads and deletes of one
// object key, or the commit when failKey is failCommitKey.
type failingPublishEngine struct {
	world.Engine
	failKey string
}

// NewTransaction wraps the engine's transaction to inject the failure.
func (e *failingPublishEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}
	return &failingPublishTx{Tx: tx, failKey: e.failKey}, nil
}

// failingPublishTx is a transaction that fails one step of a publish.
type failingPublishTx struct {
	world.Tx
	failKey string
}

// GetObject fails a read of the failing key.
func (t *failingPublishTx) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	if key == t.failKey {
		return nil, false, errPublishStep
	}
	return t.Tx.GetObject(ctx, key)
}

// DeleteObject fails a delete of the failing key.
func (t *failingPublishTx) DeleteObject(ctx context.Context, key string) (bool, error) {
	if key == t.failKey {
		return false, errPublishStep
	}
	return t.Tx.DeleteObject(ctx, key)
}

// DeleteObjects deletes each key through DeleteObject so the failing key fails.
func (t *failingPublishTx) DeleteObjects(ctx context.Context, keys []string) ([]bool, error) {
	return world.DeleteObjectsEach(ctx, t, keys)
}

// Commit fails when the commit is the failing step.
func (t *failingPublishTx) Commit(ctx context.Context) error {
	if t.failKey == failCommitKey {
		return errPublishStep
	}
	return t.Tx.Commit(ctx)
}

// TestPublishGitCloneCommitsTogether checks that a clone publish creates the
// repository, moves the Space index and deletes the wizard together, and that
// a failure or a refusal at any step leaves all three as they were.
func TestPublishGitCloneCommitsTogether(t *testing.T) {
	const wizardKey, repoKey = "wizard/git/publish", "git/publish"
	cases := []struct {
		name string
		// failKey selects the injected failure, or "" for none.
		failKey string
		// wizardGone skips creating the wizard.
		wizardGone bool
		// repoTaken creates an object at the repository key first.
		repoTaken bool
		// subIndex points the Space index at a path under the wizard.
		subIndex bool
		// wantErr reports whether the publish error is the expected one.
		wantErr func(error) bool
	}{
		{name: "settings read fails", failKey: space_world.SpaceSettingsObjectKey, wantErr: isPublishStep},
		{name: "wizard delete fails", failKey: wizardKey, wantErr: isPublishStep},
		{name: "commit fails", failKey: failCommitKey, wantErr: isPublishStep},
		{name: "wizard already deleted", wizardGone: true, wantErr: func(err error) bool {
			return errors.Is(err, ErrWizardGone)
		}},
		{name: "repository key taken", repoTaken: true, wantErr: func(err error) bool {
			var taken *GitRepoKeyTakenError
			return errors.As(err, &taken) && taken.Key == repoKey
		}},
		{name: "publish commits", wantErr: isNil},
		{name: "index under the wizard stays", subIndex: true, wantErr: isNil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tb := world_testbed.MustDefault(t, ctx, world_testbed.WithWorldVerbose(false))
			ws := tb.WorldState

			// A wizard object that the Space index references,
			// unless the wizard is gone.
			mustCreate := func(key string) {
				obj, err := ws.CreateObject(ctx, key, nil)
				world.ReleaseObjectState(obj)
				if err != nil {
					t.Fatal(err)
				}
			}
			if !tc.wizardGone {
				mustCreate(wizardKey)
			}
			if tc.repoTaken {
				mustCreate(repoKey)
			}
			index := wizardKey
			if tc.subIndex {
				index = wizardKey + "/sub"
			}
			settings := &space_world.SpaceSettings{IndexPath: index}
			_, _, err := world.AccessWorldObject(ctx, ws, space_world.SpaceSettingsObjectKey, true, func(bcs *block.Cursor) error {
				bcs.SetBlock(settings, true)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			err = world_types.SetObjectType(ctx, ws, space_world.SpaceSettingsObjectKey, space_world.SpaceSettingsTypeID)
			if err != nil {
				t.Fatal(err)
			}
			sender, err := peer.NewPeer(nil)
			if err != nil {
				t.Fatal(err)
			}

			// Publish an empty repository through the failing engine.
			eng := &failingPublishEngine{Engine: tb.Engine, failKey: tc.failKey}
			resource := NewWizardResource(nil, eng, wizardKey, nil)
			defer resource.Close()
			err = resource.publishGitClone(ctx, repoKey, nil, nil, sender.GetPeerID())
			if !tc.wantErr(err) {
				t.Fatalf("unexpected publish result: %v", err)
			}

			// The repository, the index and the wizard all moved,
			// or none did. An index that references a path under
			// the wizard never moves.
			published := err == nil
			repoObj, repoFound, err := ws.GetObject(ctx, repoKey)
			world.ReleaseObjectState(repoObj)
			if err != nil {
				t.Fatal(err)
			}
			wizardObj, wizardFound, err := ws.GetObject(ctx, wizardKey)
			world.ReleaseObjectState(wizardObj)
			if err != nil {
				t.Fatal(err)
			}
			got, err := space_world.LookupSpaceSettingsBody(ctx, ws)
			if err != nil {
				t.Fatal(err)
			}
			wantRepo, wantWizard, wantIndex := tc.repoTaken, !tc.wizardGone, index
			if published {
				wantRepo, wantWizard = true, false
				if !tc.subIndex {
					wantIndex = repoKey
				}
			}
			if repoFound != wantRepo || wizardFound != wantWizard || got.GetIndexPath() != wantIndex {
				t.Fatalf("repo %v, wizard %v, index %q; want repo %v, wizard %v, index %q",
					repoFound, wizardFound, got.GetIndexPath(), wantRepo, wantWizard, wantIndex)
			}
		})
	}
}

// stalledCloneEngine stalls each clone before it reaches the network.
type stalledCloneEngine struct {
	world.Engine
}

// StageWorldState waits until the clone is canceled.
func (e *stalledCloneEngine) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestStartGitCloneRepeat checks that a repeat of the running clone request
// returns its progress, and that a different request is refused meanwhile.
func TestStartGitCloneRepeat(t *testing.T) {
	// Create a wizard whose clones do not finish.
	const wizardKey = "wizard/git/repeat"
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx, world_testbed.WithWorldVerbose(false))
	obj, err := tb.WorldState.CreateObject(ctx, wizardKey, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	resource := NewWizardResource(nil, &stalledCloneEngine{Engine: tb.Engine}, wizardKey, nil)
	defer resource.Close()

	// Build one valid clone request.
	sender, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := (&s4wave_git.CreateGitRepoWizardOp{
		ObjectKey: "git/repeat", Name: "repeat", Clone: true,
		CloneOpts: &git_block.CloneOpts{Url: "https://git.invalid/repeat.git"},
	}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	req := &wizard.StartGitCloneRequest{
		ObjectKey: "git/repeat", Name: "repeat", ConfigData: conf, OpSender: sender.GetPeerID().String(),
	}

	// Send the request twice. Both report the one running clone.
	for i := range 2 {
		resp, err := resource.StartGitClone(ctx, req.CloneVT())
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		progress := resp.GetProgress()
		if progress.GetState() != wizard.GitCloneProgressState_GIT_CLONE_PROGRESS_STATE_RUNNING || progress.GetObjectKey() != "git/repeat" {
			t.Fatalf("request %d reported %v", i+1, progress)
		}
	}

	// Refuse another repository while the clone runs.
	other := req.CloneVT()
	other.ObjectKey = "git/other"
	if _, err := resource.StartGitClone(ctx, other); err == nil {
		t.Fatal("a second repository was accepted while a clone runs")
	}
}

// isPublishStep reports whether err is the injected publish failure.
func isPublishStep(err error) bool {
	return errors.Is(err, errPublishStep)
}

// isNil reports whether the publish succeeded.
func isNil(err error) bool {
	return err == nil
}
