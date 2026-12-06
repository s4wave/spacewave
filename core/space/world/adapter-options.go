package space_world

import (
	"os"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
)

// defaultMaxPendingBytes bounds the World pages an Adapter keeps in memory
// when its options set no bound.
const defaultMaxPendingBytes = 64 << 20

// defaultKeepStagedMaxBytes caps the bytes a single stage keeps in memory on a
// Space World before spilling larger builds to the inner Volume stage outside
// the adopting writer's turn.
const defaultKeepStagedMaxBytes = 256 << 10

// keepStagedEnv holds the environment variable's name. Set to "1", every stage
// keeps its pages in memory up to MaxPendingBytes; set to "0", stages store
// immediately without keeping; unset keeps small stages up to
// defaultKeepStagedMaxBytes so small staged object writes land in SetRoots
// while large imports spill outside the writer's turn.
const keepStagedEnv = "SPACEWAVE_KEEP_STAGED"

// keepStagedMode records the SPACEWAVE_KEEP_STAGED value read once at start.
var keepStagedMode = os.Getenv(keepStagedEnv)

// AdapterOptions configures an Adapter.
type AdapterOptions struct {
	// Bus resolves World operations and plugin handlers, or is nil.
	Bus bus.Bus
	// StepFactorySet builds the World block transformers.
	StepFactorySet *block_transform.StepFactorySet
	// EngineID identifies the Space World on the bus.
	EngineID string
	// OpTypes resolves the World operations replay applies before the bus.
	OpTypes OpTypes
	// DisableLookup resolves operations with OpTypes alone.
	DisableLookup bool
	// InitWorldOp overrides the operation an owner queues to initialize an
	// empty World.
	InitWorldOp *InitWorldOp
	// MaxPendingBytes bounds the World pages kept in memory before the
	// adapter stores the head World under the replay cursor root. Zero is
	// defaultMaxPendingBytes.
	MaxPendingBytes int
	// FenceTimeout bounds the wait of a storage fence for every writer
	// device's answer. Zero is defaultFenceTimeout.
	FenceTimeout time.Duration
	// Verbose logs every operation's outcome.
	Verbose bool
	// ReaderPinDelay sets how long a replaced head a reader still holds
	// waits before the engine pins it, or is nil for the engine's default
	// delay.
	ReaderPinDelay *time.Duration

	// transient replays without holding roots or saving the cursor, for a
	// one-off replay beside the Space's own adapter.
	transient bool
	// settles is the controller's settle set, shared by every adapter of
	// the Space World it runs, or nil for one of this adapter's own.
	settles *settleSet
}
