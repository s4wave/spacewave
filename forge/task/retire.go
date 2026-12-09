package forge_task

import (
	"context"
	"os"

	"github.com/aperturerobotics/cayley/quad"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	identity_world "github.com/s4wave/spacewave/identity/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/util/confparse"
)

// PredObjectRetired records that a Task or one of its attempts needs no further
// worker demand once complete. The self edge preserves the retirement intent
// across restarts.
const PredObjectRetired = quad.IRI("forge/retired")

// retireWalkHistory restores the original retirement, which marks and
// reconciles every Pass and Execution of the Task in the caller's transaction
// and never releases superseded attempts of a live Task. Set
// SPACEWAVE_FORGE_RETIRE=walk to select it; the process reads it at start. The
// walk is O(attempts) in one write, so a long-lived Task can hold the World
// writer past its lease.
var retireWalkHistory = os.Getenv("SPACEWAVE_FORGE_RETIRE") == "walk"

// RetireTask ends worker demand for a one-shot Task and all its Passes and
// Executions. Complete objects lose their keypair links immediately. Unfinished
// objects retain demand until their worker observes completion. Bodies, results,
// peer authorization and history edges remain intact. The caller owns the write
// transaction. A nonempty sender must be the Task's assigned peer, as in cluster
// assignment. An empty sender uses the caller's trusted World write authority.
//
// RetireTask writes only the Task, its current Pass and that Pass's
// Executions, so its cost does not grow with the Task's history. Only the
// current Pass can be unfinished (see LookupCurrentTaskPass), and every earlier
// Pass and its Executions are superseded: ReconcileRetiredObject releases them
// whether or not the Task is retired, each in its own tracker's write.
func RetireTask(ctx context.Context, ws world.WorldState, taskKey string, sender peer.ID) error {
	// Require retirement to come from the Task's assigned peer.
	task, err := LookupTaskBody(ctx, ws, taskKey)
	if err != nil {
		return err
	}
	if sender != "" && sender.String() != task.GetPeerId() {
		return errors.New("retirement sender does not match task peer")
	}

	// Collect only this Task's attempts that can still need retirement,
	// leaving its Job and siblings live.
	passes, err := retirePasses(ctx, ws, taskKey, task)
	if err != nil {
		return err
	}
	executions, err := forge_pass.ListPassExecutions(ctx, ws, passes...)
	if err != nil {
		return err
	}
	keys := append([]string{taskKey}, passes...)
	keys = append(keys, executions...)

	// Persist retirement before detaching objects that already completed.
	for _, key := range keys {
		if err := ws.SetGraphQuad(ctx, newRetiredQuad(key)); err != nil {
			return err
		}
		if _, err := ReconcileRetiredObject(ctx, ws, key); err != nil {
			return err
		}
	}
	return nil
}

// retirePasses returns the Passes RetireTask marks: the current Pass, or every
// Pass when retireWalkHistory selects the original walk.
func retirePasses(ctx context.Context, ws world.WorldState, taskKey string, task *Task) ([]string, error) {
	// The original walk marks the whole history.
	if retireWalkHistory {
		return ListTaskPasses(ctx, ws, taskKey)
	}

	// Read only the current Pass's key: retirement needs no body or Target.
	nonce := task.GetPassNonce()
	if nonce == 0 {
		return nil, nil
	}
	links, err := ws.LookupGraphQuads(ctx, NewTaskToPassQuad(taskKey, "", nonce), 1)
	if err != nil || len(links) == 0 {
		return nil, err
	}
	passKey, err := world.GraphValueToKey(links[0].GetObj())
	if err != nil {
		return nil, err
	}
	return []string{passKey}, nil
}

// ObjectReadyToRetire reports whether objectKey is a complete Task, Pass, or
// Execution eligible to lose its worker keypair assignment edges. It only
// reads ws and never mutates state.
func ObjectReadyToRetire(ctx context.Context, ws world.WorldState, objectKey string) (bool, error) {
	// Read the complete state from ws to decide whether worker demand can end.
	objectType, err := world_types.GetObjectType(ctx, ws, objectKey)
	if err != nil {
		return false, err
	}
	switch objectType {
	case TaskTypeID:
		return taskReleased(ctx, ws, objectKey)
	case forge_pass.PassTypeID:
		return passReleased(ctx, ws, objectKey)
	case forge_execution.ExecutionTypeID:
		return executionReleased(ctx, ws, objectKey)
	default:
		return false, nil
	}
}

// ReconcileRetiredObject removes keypair demand for a complete Task, Pass or
// Execution that needs no worker: one marked retired, or a Pass, or an
// Execution of a Pass, that its Task has superseded with a later Pass. It
// returns true once demand can end. The caller owns the write transaction.
// Workers call ReconcileRetiredObject on object revisions so final result
// writes and cancellation drain finish before their controllers are released.
// A superseded attempt's tracker reads its Task, so it reconciles when the Task
// admits the next Pass.
func ReconcileRetiredObject(ctx context.Context, ws world.WorldState, objectKey string) (bool, error) {
	// Read the complete state from the current transaction before removing demand.
	release, err := ObjectReadyToRetire(ctx, ws, objectKey)
	if err != nil || !release {
		return false, err
	}

	// Remove only assignment edges, preserving result and custody history.
	links, err := ws.LookupGraphQuads(ctx, identity_world.NewObjectToKeypairQuad(objectKey, ""), 0)
	if err != nil {
		return false, err
	}
	for _, link := range links {
		if err := ws.DeleteGraphQuad(ctx, link); err != nil {
			return false, err
		}
	}
	return true, nil
}

// taskReleased reports whether a Task is retired and complete. A Task is never
// superseded: an ordinary reactive Task keeps its worker.
func taskReleased(ctx context.Context, ws world.WorldState, taskKey string) (bool, error) {
	// Release a Task only on its own retirement mark and complete body.
	retired, err := isRetired(ctx, ws, taskKey)
	if err != nil || !retired {
		return false, err
	}
	body, err := LookupTaskBody(ctx, ws, taskKey)
	if err != nil {
		return false, err
	}
	return body.IsComplete(), nil
}

// passReleased reports whether a Pass is complete and either retired or
// superseded by its Task.
func passReleased(ctx context.Context, ws world.WorldState, passKey string) (bool, error) {
	// Release a complete Pass if retired or superseded. The original walk reads
	// no body before finding the retirement mark.
	retired, err := isRetired(ctx, ws, passKey)
	if err != nil || (!retired && retireWalkHistory) {
		return false, err
	}
	body, err := world.LookupObjectBody[forge_pass.Pass](ctx, ws, passKey)
	if err != nil || !body.IsComplete() {
		return false, err
	}
	if retired {
		return true, nil
	}
	return passSuperseded(ctx, ws, passKey, body)
}

// executionReleased reports whether an Execution is complete and either retired
// or part of a complete Pass that its Task superseded.
func executionReleased(ctx context.Context, ws world.WorldState, executionKey string) (bool, error) {
	// Release a complete Execution if retired or its Pass is superseded. The
	// original walk reads no body before finding the retirement mark.
	retired, err := isRetired(ctx, ws, executionKey)
	if err != nil || (!retired && retireWalkHistory) {
		return false, err
	}
	body, err := world.LookupObjectBody[forge_execution.Execution](ctx, ws, executionKey)
	if err != nil || !body.IsComplete() {
		return false, err
	}
	if retired {
		return true, nil
	}

	// Follow the Execution's parent link to its Pass, if any.
	passKey, err := world_parent.GetObjectParent(ctx, ws, executionKey)
	if err != nil || passKey == "" {
		return false, err
	}
	passType, err := world_types.GetObjectType(ctx, ws, passKey)
	if err != nil || passType != forge_pass.PassTypeID {
		return false, err
	}
	pass, err := world.LookupObjectBody[forge_pass.Pass](ctx, ws, passKey)
	if err != nil || !pass.IsComplete() {
		return false, err
	}
	return passSuperseded(ctx, ws, passKey, pass)
}

// passSuperseded reports whether the Pass's parent Task has admitted a later
// Pass. TxStart admits a Pass only after every earlier Pass completes, so no
// worker writes a superseded Pass or its Executions again.
func passSuperseded(ctx context.Context, ws world.WorldState, passKey string, pass *forge_pass.Pass) (bool, error) {
	// Follow the Pass's parent link to its Task, if any.
	taskKey, err := world_parent.GetObjectParent(ctx, ws, passKey)
	if err != nil || taskKey == "" {
		return false, err
	}
	taskType, err := world_types.GetObjectType(ctx, ws, taskKey)
	if err != nil || taskType != TaskTypeID {
		return false, err
	}
	task, err := LookupTaskBody(ctx, ws, taskKey)
	if err != nil {
		return false, err
	}
	return pass.GetPassNonce() < task.GetPassNonce(), nil
}

// isRetired reports whether the object carries its retirement self edge.
func isRetired(ctx context.Context, ws world.WorldState, objectKey string) (bool, error) {
	quads, err := ws.LookupGraphQuads(ctx, newRetiredQuad(objectKey), 1)
	return len(quads) != 0, err
}

// newRetiredQuad builds the retirement self edge of an object.
func newRetiredQuad(objectKey string) world.GraphQuad {
	return world.NewGraphQuadWithKeys(objectKey, PredObjectRetired.String(), objectKey, "")
}

// ReactivateTask restores worker demand when an explicit retry reopens a retired
// Task. Historical Passes and Executions remain retired. The caller owns the
// write transaction and has already validated the retry's predecessor.
func ReactivateTask(ctx context.Context, ws world.WorldState, taskKey string, assignedPeer string, sender peer.ID) error {
	// Clear the Task's retirement intent without changing its historical attempts.
	retired := newRetiredQuad(taskKey)
	links, err := ws.LookupGraphQuads(ctx, retired, 1)
	if err != nil || len(links) == 0 {
		return err
	}
	if err := ws.DeleteGraphQuad(ctx, retired); err != nil {
		return err
	}

	// Restore the Task's assigned keypair so its worker can admit the next Pass.
	if assignedPeer == "" {
		return nil
	}
	id, err := confparse.ParsePeerID(assignedPeer)
	if err != nil {
		return err
	}
	_, _, err = identity_world.LinkObjectToKeypair(ctx, ws, sender, taskKey, id, "", nil)
	return err
}

// InheritRetirement carries a parent's one-shot retirement intent into an
// attempt created while the parent's final outcome is still draining. The
// caller owns the creation transaction. Ordinary reactive parents leave no
// retirement edge.
func InheritRetirement(ctx context.Context, ws world.WorldState, parentKey, childKey string) error {
	// Read retirement intent from the same transaction that creates the attempt.
	retired, err := isRetired(ctx, ws, parentKey)
	if err != nil || !retired {
		return err
	}

	// Keep the new attempt assigned until it writes its own complete result.
	return ws.SetGraphQuad(ctx, newRetiredQuad(childKey))
}
