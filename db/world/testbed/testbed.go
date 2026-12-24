package testbed

import (
	"context"
	"testing"

	boilerplate_controller "github.com/aperturerobotics/controllerbus/example/boilerplate/controller"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/core"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block_engine "github.com/s4wave/spacewave/db/world/block/engine"
)

// Testbed is a constructed testbed.
type Testbed struct {
	*testbed.Testbed

	// EngineBucketID is the bucket the engine is attached to.
	EngineBucketID string
	// EngineVolumeID is the volume the engine uses for state.
	EngineVolumeID string
	// EngineObjectStoreID is the object store the engine uses for state.
	EngineObjectStoreID string
	// EngineID is the engine identifier on the bus.
	EngineID string
	// Engine resolves the running world engine on the bus.
	Engine world.Engine
	// WorldState contains the Engine's state.
	WorldState world.WorldState
}

// NewTestbed constructs a new world testbed from a Hydra testbed. Releasing the
// testbed stops the World engine and waits for it before it closes the volume.
func NewTestbed(tb *testbed.Testbed, opts ...Option) (*Testbed, error) {
	// Require the Hydra testbed that supplies World storage and controllers.
	if tb == nil {
		return nil, errors.New("testbed cannot be nil")
	}

	// Apply the requested World engine logging and changelog options.
	var worldVerbose, enableChangelog bool
	for _, opt := range opts {
		switch o := opt.(type) {
		case *withWorldVerbose:
			worldVerbose = o.verbose
		case *withChangelog:
			enableChangelog = true
		case *withLogger:
			// Handled when constructing the underlying Hydra testbed.
		default:
			return nil, errors.Errorf("unrecognized testbed option: %#v", o)
		}
	}

	// Attach the World testbed to the Hydra context and bus.
	t := &Testbed{Testbed: tb}
	ctx, b, sr := tb.Context, tb.Bus, tb.StaticResolver

	// Register the storage and World engine factories on the testbed bus.
	core.AddFactories(b, sr)
	sr.AddFactory(boilerplate_controller.NewFactory(tb.Bus))
	sr.AddFactory(world_block_engine.NewFactory(tb.Bus))

	// Construct the world engine.
	t.EngineID = "testbed-engine"
	t.EngineVolumeID = tb.Volume.GetID()
	t.EngineBucketID = tb.BucketId
	t.EngineObjectStoreID = t.EngineID + "-store"

	// Configure the World engine with its initial bucket object and transform.
	transformConf, err := NewEngineTransformConfig(t.EngineBucketID)
	if err != nil {
		return nil, err
	}
	initRef := &bucket.ObjectRef{
		BucketId:      t.EngineBucketID,
		TransformConf: transformConf,
	}
	engConf := world_block_engine.NewConfig(
		t.EngineID,
		t.EngineVolumeID, t.EngineBucketID,
		t.EngineObjectStoreID,
		initRef,
		nil,
		enableChangelog,
	)
	engConf.Verbose = worldVerbose
	engConf.Format = WorldFormat()

	// Start the World engine. An engine that exits ends the wait below.
	startCtx, cancelStart := context.WithCancelCause(ctx)
	defer cancelStart(nil)
	relEngine, err := tb.StartController(ctx, engConf, func(err error) {
		cancelStart(errors.Wrap(err, "world engine exited"))
	})
	if err != nil {
		return nil, err
	}

	// Wait until the engine serves the World or fails.
	eng := world.NewBusEngine(ctx, b, t.EngineID)
	if _, err := eng.GetSeqno(startCtx); err != nil {
		// Prefer the engine's own error, which stopping it would replace.
		if cause := context.Cause(startCtx); cause != nil {
			err = cause
		}
		relEngine()
		return nil, err
	}

	// Stop the engine before the testbed closes its volume.
	tb.AddReleaseFunc(relEngine)
	t.Engine = eng
	t.WorldState = world.NewEngineWorldState(eng, true)
	return t, nil
}

// Default constructs the default testbed arrangement.
func Default(ctx context.Context, opts ...Option) (*Testbed, error) {
	// Resolve the caller logger or fall back to the quiet default logger.
	le := loggerFromOptions(opts)

	// Construct the Hydra storage testbed for the World engine.
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		return nil, err
	}

	// Attach the World engine and release Hydra storage if attachment fails.
	tb2, err := NewTestbed(tb, opts...)
	if err != nil {
		tb.Release()
		return nil, err
	}
	return tb2, nil
}

// MustDefault constructs the default testbed arrangement, failing t if
// construction fails and releasing the testbed when the test finishes.
func MustDefault(t testing.TB, ctx context.Context, opts ...Option) *Testbed {
	// Construct the World testbed and register release with the test lifetime.
	t.Helper()
	tb, err := Default(ctx, opts...)
	if err != nil {
		t.Fatal(err)
		return nil
	}
	t.Cleanup(tb.Release)
	return tb
}

// WithTestbedOptions constructs the testbed with the given testbed options.
func WithTestbedOptions(ctx context.Context, testbedOptions []testbed.Option, worldOpts []Option) (*Testbed, error) {
	// Resolve the caller logger or fall back to the quiet default logger.
	le := loggerFromOptions(worldOpts)

	// Construct the Hydra storage testbed for the World engine.
	tb, err := testbed.NewTestbed(ctx, le, testbedOptions...)
	if err != nil {
		return nil, err
	}

	// Attach the World engine and release Hydra storage if attachment fails.
	tb2, err := NewTestbed(tb, worldOpts...)
	if err != nil {
		tb.Release()
		return nil, err
	}
	return tb2, nil
}
