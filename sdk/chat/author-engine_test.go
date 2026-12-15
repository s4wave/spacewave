package spacewave_chat

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// chatAuthorEngine supplies a test participant while retaining real World storage.
type chatAuthorEngine struct {
	world.Engine
	device peer.ID
	person string
	// owner binds the participant's Space owner role to each operation, as
	// the Space engine binds it from the accepted config.
	owner bool
}

// OperationAuthor returns the test participant's accepted author.
func (e *chatAuthorEngine) OperationAuthor(context.Context) (peer.ID, string, error) {
	return e.device, e.person, nil
}

// NewTransaction binds the participant's role to each operation the
// transaction applies.
func (e *chatAuthorEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	// Open the transaction on the underlying World engine.
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}

	// Wrap it so its operations run with the participant's role.
	return &chatAuthorTx{Tx: tx, owner: e.owner}, nil
}

// chatAuthorTx applies operations with the test participant's role.
type chatAuthorTx struct {
	world.Tx
	owner bool
}

// ApplyWorldOp applies op with the participant's Space owner role.
func (t *chatAuthorTx) ApplyWorldOp(ctx context.Context, op world.Operation, sender peer.ID) (uint64, bool, error) {
	return t.Tx.ApplyWorldOp(world.WithOperationOwner(ctx, t.owner), op, sender)
}

// newChatResource constructs a local-only test participant.
func newChatResource(t *testing.T, ws world.WorldState, engine world.Engine, objectKey, device string) *ChatResource {
	t.Helper()
	return newChatResourceForPerson(t, ws, engine, objectKey, device, device)
}

// newChatResourceForPerson constructs a test participant with an accepted entity.
func newChatResourceForPerson(t *testing.T, ws world.WorldState, engine world.Engine, objectKey, device, person string) *ChatResource {
	t.Helper()
	return newChatResourceForRole(t, ws, engine, objectKey, device, person, false)
}

// newChatResourceForRole constructs a test participant with an accepted
// entity and its Space owner role.
func newChatResourceForRole(t *testing.T, ws world.WorldState, engine world.Engine, objectKey, device, person string, owner bool) *ChatResource {
	// Attribute author fixture errors to the calling test.
	t.Helper()

	// Bind the test participant to a World engine with an accepted author.
	if engine != nil {
		engine = &chatAuthorEngine{Engine: engine, device: peer.ID(device), person: person, owner: owner}
	}

	// Construct the channel Resource through its production author binding.
	resource, err := NewChatResource(t.Context(), ws, engine, objectKey)
	if err != nil {
		t.Fatal(err)
	}
	return resource
}
