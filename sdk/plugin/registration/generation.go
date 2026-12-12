package s4wave_plugin_registration

import (
	"context"
	"slices"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	s4wave_plugin "github.com/s4wave/spacewave/sdk/plugin"
)

// corePluginID is the plugin that serves the capability registries.
const corePluginID = "spacewave-core"

// RegisterFunc makes a plugin's registrations through scope and returns the
// references that hold them, including those made before an error. client
// owns every returned reference.
type RegisterFunc func(
	ctx context.Context,
	client resource_client.ReferenceCreator,
	scope srpc.Client,
) ([]resource_client.ResourceRef, error)

// Holder publishes a Go plugin's capabilities on the core plugin. A startup
// controller embeds a Holder and calls Hold from Execute, so the plugin reports
// ready only after its first registration pass settles.
type Holder struct {
	// register makes the plugin's registrations.
	register RegisterFunc
	// settled is closed once the first registration pass settles.
	settled chan struct{}
	// settleOnce closes settled.
	settleOnce sync.Once
}

// NewHolder constructs a Holder that registers with register.
func NewHolder(register RegisterFunc) *Holder {
	return &Holder{register: register, settled: make(chan struct{})}
}

// WaitInitialCapabilities returns once the first registration pass has
// admitted the registrations, found a historical worker, or failed.
func (h *Holder) WaitInitialCapabilities(ctx context.Context) error {
	select {
	case <-h.settled:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// settle records that the first registration pass has settled.
func (h *Holder) settle() {
	h.settleOnce.Do(func() {
		close(h.settled)
	})
}

// Hold publishes this Go plugin's capabilities on the core plugin until ctx
// ends. It registers in the plugin's private generation, then admits the
// registrations together, so a Space plugin's capabilities route to its own
// installation. A historical worker registers nothing and waits for ctx.
func (h *Holder) Hold(ctx context.Context, b bus.Bus) error {
	// A pass that fails settles too: callers then see the missing capability.
	defer h.settle()

	// Connect to the core plugin's root Resource.
	resources, err := s4wave_plugin.ConnectPluginResources(ctx, b, corePluginID)
	if err != nil {
		return err
	}
	defer resources.Release()
	root, rootRef, err := resources.OpenRootClient()
	if err != nil {
		return err
	}
	defer rootRef.Release()

	// Open the generation scope. A historical worker gets none.
	scopeRef, prepared, err := prepareGenerationWithState(ctx, b, resources, root)
	if err != nil {
		return err
	}
	if scopeRef == nil {
		h.settle()
		<-ctx.Done()
		return nil
	}
	defer scopeRef.Release()
	scope, err := scopeRef.GetClient()
	if err != nil {
		return err
	}

	// Register through the scope, then admit immediately on initial load or
	// wait for the scheduler's Activation.Activate call on a prepared swap.
	refs, err := h.register(ctx, resources, scope)
	defer func() {
		for _, ref := range slices.Backward(refs) {
			ref.Release()
		}
	}()
	if err != nil {
		return err
	}
	if prepared {
		relAct, err := registerPreparedActivation(ctx, b, scope)
		if err != nil {
			return errors.Wrap(err, "register prepared activation")
		}
		defer relAct()
	} else {
		if err := Activate(ctx, scope); err != nil {
			return errors.Wrap(err, "activate registrations")
		}
	}
	h.settle()
	<-ctx.Done()
	return nil
}

// PrepareGeneration opens the private registration scope of this Go plugin's
// generation beneath the core root Resource. The plugin host supplies the
// family, the immutable manifest, and the installation binding, so instances of
// the plugin in several Spaces never collide on capability names.
//
// Registrations made through the returned scope stay hidden until Activate
// admits them together. Releasing the scope hides the whole generation. A
// historical worker publishes no current registrations and gets a nil scope.
func PrepareGeneration(
	ctx context.Context,
	b bus.Bus,
	core resource_client.ReferenceCreator,
	root srpc.Client,
) (resource_client.ResourceRef, error) {
	scopeRef, _, err := prepareGenerationWithState(ctx, b, core, root)
	return scopeRef, err
}

// prepareGenerationWithState opens the generation scope and reports whether the
// host launched this worker as a prepared replacement candidate.
func prepareGenerationWithState(
	ctx context.Context,
	b bus.Bus,
	core resource_client.ReferenceCreator,
	root srpc.Client,
) (resource_client.ResourceRef, bool, error) {
	// Read this worker's identity from its plugin host.
	serviceID := bldr_plugin.HostServiceIDPrefix + bldr_plugin.SRPCPluginHostServiceID
	hostClients, _, hostRef, err := bifrost_rpc.ExLookupRpcClient(ctx, b, serviceID, "", true, nil)
	if err != nil {
		return nil, false, errors.Wrap(err, "look up plugin host")
	}
	defer hostRef.Release()
	host := bldr_plugin.NewSRPCPluginHostClientWithServiceID(hostClients[0], serviceID)
	info, err := host.GetPluginInfo(ctx, &bldr_plugin.GetPluginInfoRequest{})
	if err != nil {
		return nil, false, errors.Wrap(err, "get plugin info")
	}
	if info.GetHistorical() {
		return nil, false, nil
	}

	// Require the plugin identity and immutable manifest root.
	manifestRoot := info.GetManifestRef().GetManifestRef().GetRootRef().GetHash().MarshalString()
	if info.GetPluginId() == "" || manifestRoot == "" {
		return nil, false, errors.New("plugin has no immutable manifest")
	}

	// Open the generation scope under the caller's core Resource client.
	resp, err := NewSRPCRegistrationServiceClient(root).Prepare(ctx, &PrepareRequest{
		PluginId:     info.GetPluginId(),
		ManifestRoot: manifestRoot,
		InstanceKey:  info.GetInstanceKey(),
	})
	if err != nil {
		return nil, false, errors.Wrap(err, "prepare registrations")
	}

	// Wrap the returned scope resource for the caller.
	if resp.GetResourceId() == 0 {
		return nil, false, errors.New("plugin registration scope returned no resource id")
	}
	return core.CreateResourceReference(resp.GetResourceId()), info.GetPrepared(), nil
}

// registerPreparedActivation exposes bldr.plugin.Activation on the plugin bus
// so the scheduler activates scope atomically after startup completes.
func registerPreparedActivation(ctx context.Context, b bus.Bus, scope srpc.Client) (func(), error) {
	// Build a mux with a single-shot Activation handler for scope.
	mux := srpc.NewMux()
	act := &preparedScopeActivation{scope: scope}
	if err := bldr_plugin.SRPCRegisterActivation(mux, act); err != nil {
		return nil, err
	}
	return b.AddController(ctx, &preparedActivationController{mux: mux}, nil)
}

// preparedScopeActivation activates one prepared registration scope on demand.
type preparedScopeActivation struct {
	scope srpc.Client
	once  sync.Once
	err   error
}

// Check confirms this candidate supports prepared activation.
func (*preparedScopeActivation) Check(context.Context, *bldr_plugin.CheckActivationRequest) (*bldr_plugin.CheckActivationResponse, error) {
	return &bldr_plugin.CheckActivationResponse{}, nil
}

// Activate admits the prepared registration generation once.
func (a *preparedScopeActivation) Activate(ctx context.Context, _ *bldr_plugin.ActivatePluginRequest) (*bldr_plugin.ActivatePluginResponse, error) {
	a.once.Do(func() {
		a.err = Activate(ctx, a.scope)
	})
	if a.err != nil {
		return nil, a.err
	}
	return &bldr_plugin.ActivatePluginResponse{}, nil
}

// preparedActivationController resolves LookupRpcService for Activation on the bus.
type preparedActivationController struct {
	mux srpc.Mux
}

// GetControllerInfo returns metadata for the prepared activation controller.
func (*preparedActivationController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		"sdk/plugin/registration/activation",
		controller.MustParseVersion("0.0.1"),
		"prepared registration activation controller",
	)
}

// Execute waits until ctx is canceled.
func (*preparedActivationController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// HandleDirective resolves LookupRpcService for bldr.plugin.Activation.
func (c *preparedActivationController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	d, ok := di.GetDirective().(bifrost_rpc.LookupRpcService)
	if !ok || d.LookupRpcServiceID() != bldr_plugin.SRPCActivationServiceID {
		return nil, nil
	}
	return directive.R(bifrost_rpc.NewLookupRpcServiceResolver(c.mux), nil)
}

// Close is a no-op.
func (*preparedActivationController) Close() error { return nil }

// Activate atomically replaces the plugin family's visible registrations with
// those made in scope.
func Activate(ctx context.Context, scope srpc.Client) error {
	_, err := NewSRPCGenerationServiceClient(scope).Activate(ctx, &ActivateRequest{})
	return err
}
