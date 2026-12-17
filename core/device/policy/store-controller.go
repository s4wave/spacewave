package device_policy

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
)

// StoreControllerID is the controller ID publishing the daemon's PolicyStore on
// the bus.
const StoreControllerID = "device/policy/store"

// StoreControllerVersion is the version of the PolicyStore bus controller.
var StoreControllerVersion = controller.MustParseVersion("0.0.1")

// LookupPolicyStore is a directive resolving the daemon's shared PolicyStore on
// the bus.
type LookupPolicyStore interface {
	directive.Directive
	// LookupPolicyStoreTag marks the directive interface.
	LookupPolicyStoreTag()
}

// lookupPolicyStore is the concrete LookupPolicyStore directive.
type lookupPolicyStore struct{}

// NewLookupPolicyStore constructs a LookupPolicyStore directive.
func NewLookupPolicyStore() LookupPolicyStore {
	return &lookupPolicyStore{}
}

// LookupPolicyStoreTag marks the directive interface.
func (*lookupPolicyStore) LookupPolicyStoreTag() {}

// Validate validates the directive.
func (*lookupPolicyStore) Validate() error {
	return nil
}

// GetValueOptions returns options for directive value handling.
func (*lookupPolicyStore) GetValueOptions() directive.ValueOptions {
	return directive.ValueOptions{MaxValueCount: 1}
}

// IsEquivalent reports whether other matches this directive.
func (*lookupPolicyStore) IsEquivalent(other directive.Directive) bool {
	_, ok := other.(LookupPolicyStore)
	return ok
}

// Superceeds reports whether this directive supersedes another.
func (*lookupPolicyStore) Superceeds(directive.Directive) bool {
	return false
}

// GetName returns the directive name.
func (*lookupPolicyStore) GetName() string {
	return "LookupPolicyStore"
}

// GetDebugVals returns debug values for the directive.
func (*lookupPolicyStore) GetDebugVals() directive.DebugValues {
	return nil
}

// ExLookupPolicyStore looks up the daemon's PolicyStore on b. When returnIfIdle
// is true and no controller serves a PolicyStore, it returns (nil, nil, nil).
func ExLookupPolicyStore(
	ctx context.Context,
	b bus.Bus,
	returnIfIdle bool,
) (*PolicyStore, directive.Reference, error) {
	av, _, ref, err := bus.ExecOneOffTyped[*PolicyStore](
		ctx,
		b,
		NewLookupPolicyStore(),
		bus.ReturnIfIdle(returnIfIdle),
		nil,
	)
	if err != nil {
		return nil, nil, err
	}
	if av == nil {
		if ref != nil {
			ref.Release()
		}
		return nil, nil, nil
	}
	return av.GetValue(), ref, nil
}

// StoreController publishes a daemon-local PolicyStore on the controller bus so
// Space generations and plugin loaders can observe policy changes without
// polling or passing the store through intermediate resource layers.
type StoreController struct {
	// store is the shared daemon PolicyStore.
	store *PolicyStore
}

// NewStoreController constructs a StoreController publishing store.
func NewStoreController(store *PolicyStore) *StoreController {
	return &StoreController{store: store}
}

// GetControllerInfo returns controller metadata.
func (*StoreController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(StoreControllerID, StoreControllerVersion, "publishes the daemon-local Device PolicyStore")
}

// Execute does nothing; the controller resolves LookupPolicyStore directives.
func (*StoreController) Execute(context.Context) error {
	return nil
}

// HandleDirective resolves LookupPolicyStore directives with the shared store.
func (c *StoreController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if _, ok := di.GetDirective().(LookupPolicyStore); !ok || c.store == nil {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]*PolicyStore{c.store}), nil)
}

// Close releases the controller.
func (*StoreController) Close() error {
	return nil
}

// _ is a type assertion.
var _ controller.Controller = (*StoreController)(nil)
var _ LookupPolicyStore = (*lookupPolicyStore)(nil)
