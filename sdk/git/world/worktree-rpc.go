package s4wave_git_world

import (
	"context"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/world"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// worktreeRPCMethods lists the methods of GitWorktreeResourceService that a
// WorktreeRPC serves. The others return resources or streams.
var worktreeRPCMethods = []string{
	"GetWorktreeInfo",
	"StageFiles",
	"UnstageFiles",
	"CommitFiles",
	"ListIndexEntries",
	"ListStagedChanges",
	"Checkout",
}

// repoRPCMethods lists the methods of GitRepoResourceService that a WorktreeRPC
// serves. The others return resources.
var repoRPCMethods = []string{
	"ListRefs",
	"ResolveRef",
	"GetRepoInfo",
	"Log",
	"GetCommit",
	"GetDiffStat",
	"GetDiffPatch",
	"ListTreeChanges",
	"ReadBlobs",
	"CreateBranch",
	"DeleteBranch",
}

// WorktreeRPC executes encoded Git RPCs against one git/worktree object and the
// repository it links. It gives a sandbox the Git operations of its own
// checkout and nothing else in the Space.
type WorktreeRPC struct {
	// le is the logger passed to the resources.
	le *logrus.Entry
	// b is the bus passed to the resources.
	b bus.Bus
	// engine is the World engine passed to the resources.
	engine world.Engine
	// ws is the World state that holds the worktree.
	ws world.WorldState
	// worktreeKey is the object key of the worktree.
	worktreeKey string
}

// NewWorktreeRPC constructs a WorktreeRPC for the git/worktree object
// worktreeKey.
func NewWorktreeRPC(le *logrus.Entry, b bus.Bus, engine world.Engine, ws world.WorldState, worktreeKey string) *WorktreeRPC {
	return &WorktreeRPC{le: le, b: b, engine: engine, ws: ws, worktreeKey: worktreeKey}
}

// Call executes one unary RPC. payload and the result are the encoded request
// and response. Each call reads the current HEAD of the worktree, or the
// current refs of the repository, before it runs.
func (r *WorktreeRPC) Call(ctx context.Context, serviceID, methodID string, payload []byte) ([]byte, error) {
	// Select the object that serves the call.
	var factory objecttype.ObjectTypeFactory
	objectKey := r.worktreeKey
	switch {
	case serviceID == s4wave_git.SRPCGitWorktreeResourceServiceServiceID && slices.Contains(worktreeRPCMethods, methodID):
		factory = GitWorktreeFactory
	case serviceID == s4wave_git.SRPCGitRepoResourceServiceServiceID && slices.Contains(repoRPCMethods, methodID):
		factory = GitRepoFactory
		repoKey, err := git_world.WorktreeLookupRepoKey(ctx, r.ws, r.worktreeKey)
		if err != nil {
			return nil, err
		}
		objectKey = repoKey
	default:
		return nil, errors.Errorf("%s/%s is not available to a Git checkout", serviceID, methodID)
	}

	// Open the object for this call, so it observes every earlier change.
	invoker, release, err := factory(ctx, r.le, r.b, r.engine, r.ws, objectKey)
	if err != nil {
		return nil, err
	}
	defer release()

	// Invoke the method with the encoded messages.
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(invoker)))
	resp := srpc.NewRawMessage(nil, true)
	if err := client.ExecCall(ctx, serviceID, methodID, srpc.NewRawMessage(payload, false), resp); err != nil {
		return nil, err
	}
	return resp.GetData(), nil
}
