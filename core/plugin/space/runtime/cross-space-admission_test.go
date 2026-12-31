//go:build !js

package plugin_space_runtime

import (
	"context"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
	"github.com/sirupsen/logrus"
)

// lookupHookBus calls onLookup before it adds a directive.
type lookupHookBus struct {
	bus.Bus
	onLookup func()
}

// AddDirective runs the hook, then adds the directive.
func (b *lookupHookBus) AddDirective(ctx context.Context, dir directive.Directive, cb directive.ReferenceHandler) (directive.Instance, directive.Reference, error) {
	b.onLookup()
	return b.Bus.AddDirective(ctx, dir, cb)
}

// unusedResourceClient is the client of a view that never opens.
type unusedResourceClient struct {
	resource_server.ResourceClientContext
}

// TestOpenWorldViewReportsFailedAdmission opens a view of a granted, readable
// target whose World engine no one serves. The caller must learn that the target
// is not mounted, or that the grant ended meanwhile, and no lease may stay.
func TestOpenWorldViewReportsFailedAdmission(t *testing.T) {
	src := &device_policy.SpaceAddress{ProviderId: "local", AccountId: "account", SpaceId: "source"}
	dst := &device_policy.SpaceAddress{ProviderId: "local", AccountId: "account", SpaceId: "target"}
	policy := &device_policy.DevicePolicy{CrossSpaceGrant: []*device_policy.CrossSpaceGrant{{
		GrantId: "grant", Source: src, PluginId: "plugin", Target: dst,
		WorldRead: []*device_policy.WorldReadScope{{TypeId: "test/note"}},
	}}}
	for _, tc := range []struct {
		name   string
		revoke bool
		want   string
	}{
		{"unserved", false, s4wave_space_bridge.ErrCodeTargetUnmounted},
		{"revoked", true, s4wave_space_bridge.ErrCodeRevoked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Grant the target and mark it ready on a bus without an engine.
			le := logrus.NewEntry(logrus.New())
			parent, _, err := controllerbus_core.NewCoreBus(t.Context(), le)
			if err != nil {
				t.Fatal(err)
			}
			hook := &lookupHookBus{Bus: parent, onLookup: func() {}}
			svc := newCrossSpaceBridgeService(le, hook, src, nil, nil)
			svc.table.reconcilePolicy(policy)
			svc.table.setTargetState(dst, crossSpaceTargetState{mounted: true, roleOK: true})
			if tc.revoke {
				hook.onLookup = func() { svc.table.reconcilePolicy(nil) }
			}

			// Open the view.
			ctx := resource_server.WithResourceClientContext(t.Context(), unusedResourceClient{})
			endpoint := &crossSpaceBridgePluginEndpoint{svc: svc, pluginID: "plugin"}
			_, err = endpoint.OpenWorldView(ctx, &s4wave_space_bridge.OpenWorldViewRequest{Target: dst})
			if got := s4wave_space_bridge.ErrorCode(err); got != tc.want {
				t.Fatalf("error = %v with code %q, want code %q", err, got, tc.want)
			}
			if n := svc.table.activeLeaseCount(); n != 0 {
				t.Fatalf("%d leases stayed open", n)
			}
		})
	}
}
