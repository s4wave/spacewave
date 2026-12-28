package s4wave_flowgraph

import (
	"context"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
)

// LookupFlowgraphNodeType is a directive to look up a Flowgraph node type for
// the nodes of one World. A Space plugin registers its node types for its own
// installation, so the World engine ID selects that installation's types.
// Core node types serve every World.
type LookupFlowgraphNodeType interface {
	// Directive indicates LookupFlowgraphNodeType is a directive.
	directive.Directive

	// LookupFlowgraphNodeTypeEngineID returns the ID of the World engine that
	// holds the Flowgraph.
	LookupFlowgraphNodeTypeEngineID() string
	// LookupFlowgraphNodeTypeID returns the node type ID to look up.
	LookupFlowgraphNodeTypeID() string
	// LookupFlowgraphNodeTypeObserves reports whether the caller only asks
	// what is supplied now, so no plugin may be started to answer.
	LookupFlowgraphNodeTypeObserves() bool
}

// LookupFlowgraphNodeTypeValue is the result type for LookupFlowgraphNodeType.
type LookupFlowgraphNodeTypeValue = FlowgraphNodeType

// ExLookupFlowgraphNodeType looks up a node type for the World engineID on the
// bus. It waits until a controller supplies the type, so a type from a
// controller that loads later resolves then. Release the reference when done
// with the node type.
func ExLookupFlowgraphNodeType(
	ctx context.Context,
	b bus.Bus,
	engineID, typeID string,
) (FlowgraphNodeType, directive.Reference, error) {
	av, _, avRef, err := bus.ExecOneOffTyped[LookupFlowgraphNodeTypeValue](ctx, b, NewLookupFlowgraphNodeType(engineID, typeID), nil, nil)
	if err != nil {
		return nil, nil, err
	}
	return av.GetValue(), avRef, nil
}

// ExCheckFlowgraphNodeType reports whether a controller supplies a node type to
// the World engineID now. It starts no plugin and does not wait for one.
func ExCheckFlowgraphNodeType(ctx context.Context, b bus.Bus, engineID, typeID string) (bool, error) {
	nodeType, err := ExObserveFlowgraphNodeType(ctx, b, engineID, typeID)
	return nodeType != nil, err
}

// ExObserveFlowgraphNodeType returns the node type a controller supplies to the
// World engineID now, or nil when none does. It starts no plugin and does not
// wait for one. The value may be released once the call returns, so use it only
// to describe the type.
func ExObserveFlowgraphNodeType(ctx context.Context, b bus.Bus, engineID, typeID string) (FlowgraphNodeType, error) {
	av, _, avRef, err := bus.ExecOneOffTyped[LookupFlowgraphNodeTypeValue](
		ctx, b, NewObserveFlowgraphNodeType(engineID, typeID), bus.ReturnWhenIdle(), nil,
	)
	if avRef != nil {
		avRef.Release()
	}
	if err != nil || av == nil {
		return nil, err
	}
	return av.GetValue(), nil
}

// ExWatchFlowgraphNodeType calls onChange each time a controller starts or stops
// supplying a node type to the World engineID. It starts no plugin. It returns
// once the bus has answered the lookup for the first time, so every later change
// calls onChange. onChange runs inside the directive's value callback and must
// return quickly without calling back into the bus. Call release to stop
// watching.
func ExWatchFlowgraphNodeType(ctx context.Context, b bus.Bus, engineID, typeID string, onChange func()) (release func(), err error) {
	// Follow the lookup's value.
	di, ref, err := bus.ExecOneOffWatchCb(
		ctx,
		func(directive.TypedAttachedValue[LookupFlowgraphNodeTypeValue]) bool {
			onChange()
			return true
		},
		b,
		NewObserveFlowgraphNodeType(engineID, typeID),
	)
	if err != nil {
		return nil, err
	}

	// Wait for the first answer, so no change goes unobserved.
	idle := make(chan struct{})
	closeIdle := sync.OnceFunc(func() { close(idle) })
	defer di.AddIdleCallback(func(isIdle bool, _ []error) {
		if isIdle {
			closeIdle()
		}
	})()
	select {
	case <-idle:
		return ref.Release, nil
	case <-ctx.Done():
		ref.Release()
		return nil, context.Cause(ctx)
	}
}

// lookupFlowgraphNodeType implements LookupFlowgraphNodeType.
type lookupFlowgraphNodeType struct {
	// engineID is the ID of the World engine that holds the Flowgraph.
	engineID string
	// typeID is the node type ID to look up.
	typeID string
	// observes is set when the lookup must not start a plugin.
	observes bool
}

// NewLookupFlowgraphNodeType constructs a LookupFlowgraphNodeType directive that
// demands the type, so a loader may start the plugin that supplies it.
func NewLookupFlowgraphNodeType(engineID, typeID string) LookupFlowgraphNodeType {
	return &lookupFlowgraphNodeType{engineID: engineID, typeID: typeID}
}

// NewObserveFlowgraphNodeType constructs a LookupFlowgraphNodeType directive that
// resolves to what is supplied now and starts no plugin.
func NewObserveFlowgraphNodeType(engineID, typeID string) LookupFlowgraphNodeType {
	return &lookupFlowgraphNodeType{engineID: engineID, typeID: typeID, observes: true}
}

// Validate validates the directive.
func (d *lookupFlowgraphNodeType) Validate() error {
	return nil
}

// GetValueOptions returns options relating to value handling. An observing
// lookup is disposed as soon as it is unreferenced, since a lingering one would
// answer the next check with a registration released in between.
func (d *lookupFlowgraphNodeType) GetValueOptions() directive.ValueOptions {
	if d.observes {
		return directive.ValueOptions{}
	}
	return directive.ValueOptions{
		UnrefDisposeDur:            time.Millisecond * 100,
		UnrefDisposeEmptyImmediate: true,
	}
}

// LookupFlowgraphNodeTypeEngineID returns the ID of the World engine that
// holds the Flowgraph.
func (d *lookupFlowgraphNodeType) LookupFlowgraphNodeTypeEngineID() string {
	return d.engineID
}

// LookupFlowgraphNodeTypeID returns the node type ID to look up.
func (d *lookupFlowgraphNodeType) LookupFlowgraphNodeTypeID() string {
	return d.typeID
}

// LookupFlowgraphNodeTypeObserves reports whether the lookup must not start a
// plugin.
func (d *lookupFlowgraphNodeType) LookupFlowgraphNodeTypeObserves() bool {
	return d.observes
}

// IsEquivalent checks if the other directive looks up the same node type with
// the same demand.
func (d *lookupFlowgraphNodeType) IsEquivalent(other directive.Directive) bool {
	od, ok := other.(LookupFlowgraphNodeType)
	return ok && d.engineID == od.LookupFlowgraphNodeTypeEngineID() && d.typeID == od.LookupFlowgraphNodeTypeID() &&
		d.observes == od.LookupFlowgraphNodeTypeObserves()
}

// Superceeds checks if the directive overrides another.
func (d *lookupFlowgraphNodeType) Superceeds(other directive.Directive) bool {
	return false
}

// GetName returns the directive's type name.
func (d *lookupFlowgraphNodeType) GetName() string {
	return "LookupFlowgraphNodeType"
}

// GetDebugVals returns the directive arguments stringified.
func (d *lookupFlowgraphNodeType) GetDebugVals() directive.DebugValues {
	// List each argument that is set.
	vals := directive.DebugValues{}
	if d.engineID != "" {
		vals["engine-id"] = []string{d.engineID}
	}
	if d.typeID != "" {
		vals["flowgraph-node-type-id"] = []string{d.typeID}
	}
	if d.observes {
		vals["observes"] = []string{"true"}
	}
	return vals
}

// _ is a type assertion
var _ LookupFlowgraphNodeType = (*lookupFlowgraphNodeType)(nil)
