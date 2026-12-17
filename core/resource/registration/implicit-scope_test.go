package registration_test

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource "github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	quickstarts "github.com/s4wave/spacewave/core/resource/quickstart/registry"
	"github.com/s4wave/spacewave/core/resource/registration"
	plugin_registration "github.com/s4wave/spacewave/sdk/plugin/registration"
	quickstart "github.com/s4wave/spacewave/sdk/quickstart/registry"
	wizard "github.com/s4wave/spacewave/sdk/world/wizard"
)

// member is a comparable registration standing in for a stored record.
type member struct{ name string }

// TestImplicitScopeRanking checks the registry's rules for ungrouped
// registrations directly: a call from a plugin bound to an installation ranks
// as that installation's registration at priority two and is hidden from every
// other, a global call stays at priority one for all, and two ungrouped
// registrations of one installation still collide.
func TestImplicitScopeRanking(t *testing.T) {
	// Scope an ungrouped call from a plugin bound to each Space, and one from
	// a caller with no binding.
	reg := registration.NewRegistry()
	scoped := func(key string) *registration.Generation {
		// Scope a call from the plugin bound to key.
		t.Helper()
		ctx := bldr_plugin.WithPluginCaller(t.Context(), &bldr_plugin.PluginCaller{PluginId: "colors", BindingKey: key})
		generation, err := registration.FromContext(ctx, "colors")
		if err != nil || generation == nil {
			t.Fatalf("FromContext(%q) = %v, %v; want an implicit scope", key, generation, err)
		}
		return generation
	}
	globalFor := func(caller *bldr_plugin.PluginCaller) *registration.Generation {
		// Require that a call from caller registers globally.
		t.Helper()
		generation, err := registration.FromContext(bldr_plugin.WithPluginCaller(t.Context(), caller), "")
		if err != nil || generation != nil {
			t.Fatalf("FromContext(%v) = %v, %v; want a global registration", caller, generation, err)
		}
		return generation
	}
	if generation, err := registration.FromContext(t.Context(), ""); err != nil || generation != nil {
		t.Fatalf("FromContext without a caller = %v, %v; want global", generation, err)
	}
	globalFor(&bldr_plugin.PluginCaller{PluginId: "spacewave-app", HostSet: true})
	globalFor(&bldr_plugin.PluginCaller{PluginId: "colors"})

	// Register one global default and one implicit registration per Space,
	// all of the same semantic name, checking each may share the name.
	global, spaceA, spaceB := &member{"global"}, &member{"a"}, &member{"b"}
	reg.Transact(func(_ func(), _ func() <-chan struct{}) {
		if err := reg.BindLocked(global, nil); err != nil {
			t.Fatal(err)
		}
		a, b := scoped("space-a"), scoped("space-b")
		if !reg.CanShareNameLocked(global, a) || !reg.CanShareNameLocked(global, b) {
			t.Fatal("an installation's ungrouped registration collided with the global default")
		}
		if err := reg.BindLocked(spaceA, a); err != nil {
			t.Fatal(err)
		}
		if !reg.CanShareNameLocked(spaceA, b) {
			t.Fatal("ungrouped registrations of distinct Spaces collided")
		}
		if err := reg.BindLocked(spaceB, b); err != nil {
			t.Fatal(err)
		}

		// Two ungrouped registrations of one Space still collide, and the
		// later replaces the earlier only where replacement is allowed.
		if reg.CanShareNameLocked(spaceA, scoped("space-a")) {
			t.Fatal("two ungrouped registrations of one Space did not collide")
		}
		if !reg.CanReplaceUngroupedLocked(spaceA, scoped("space-a")) || reg.CanReplaceUngroupedLocked(spaceA, scoped("space-b")) {
			t.Fatal("ungrouped replacement is not limited to one Space")
		}
		if reg.CanReplaceUngroupedLocked(global, scoped("space-a")) {
			t.Fatal("an ungrouped Space registration replaced the global default")
		}
	})

	// Each installation selects its own registration over the global default,
	// and any other installation, or none, selects the global default.
	name := func(m *member) string { return "colors/app" }
	pick := func(instanceKey string) string {
		// Select the registration one installation resolves.
		var got []*member
		members := map[uint32]*member{1: global, 2: spaceA, 3: spaceB}
		reg.Transact(func(_ func(), _ func() <-chan struct{}) {
			got = registration.SelectLocked(reg, members, instanceKey, name)
		})
		if len(got) != 1 {
			t.Fatalf("installation %q selected %d registrations; want 1", instanceKey, len(got))
		}
		return got[0].name
	}
	for key, want := range map[string]string{"space-a": "a", "space-b": "b", "space-c": "global", "": "global"} {
		if got := pick(key); got != want {
			t.Fatalf("installation %q selected %q; want %q", key, got, want)
		}
	}
}

// stampedHarness composes the wizard and Quickstart registries over one
// registration boundary behind a stamped PluginRpc, as core serves its plugins.
type stampedHarness struct {
	ctx        context.Context
	wizards    *wizard.WizardRegistryResource
	quickstart *quickstarts.QuickstartRegistryResource
	plugin     bldr_plugin.SRPCPluginClient
}

// newStampedHarness builds the harness, with a deadline on its context.
func newStampedHarness(t *testing.T) *stampedHarness {
	// Compose the registries and expose preparation on the Resource root.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	groups := registration.NewRegistry()
	h := &stampedHarness{
		ctx:        ctx,
		wizards:    wizard.NewWizardRegistryResource(groups),
		quickstart: quickstarts.NewQuickstartRegistryResource(nil, nil, groups),
	}
	root := srpc.NewMux(h.wizards.GetMux(), h.quickstart.GetMux())
	if err := groups.Register(root); err != nil {
		t.Fatal(err)
	}

	// Serve the Resource root through a PluginRpc that stamps each caller.
	coreMux := srpc.NewMux()
	if err := resource_server.NewResourceServer(root, "").Register(coreMux); err != nil {
		t.Fatal(err)
	}
	pluginMux := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPlugin(pluginMux, stampedPlugin{inv: coreMux}); err != nil {
		t.Fatal(err)
	}
	h.plugin = bldr_plugin.NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux))))
	return h
}

// backend is one plugin's connection to the core Resource root.
type backend struct {
	h       *stampedHarness
	client  *resource_client.Client
	rootRef resource_client.ResourceRef
	root    srpc.Client
}

// connect opens a backend stamped with caller. The host stamps a Space's plugin
// with its plugin ID and the Space's instance key.
func (h *stampedHarness) connect(t *testing.T, caller *bldr_plugin.PluginCaller) *backend {
	// Open a Resource client over the stamped stream.
	t.Helper()
	conn := rpcstream.NewRpcStreamClient(h.plugin.PluginRpc, caller.ComponentID(), true)
	client, err := resource_client.NewClient(h.ctx, resource.NewSRPCResourceServiceClient(conn))
	if err != nil {
		t.Fatal(err)
	}

	// Reach the root Resource, which serves the registries as a plugin's root client does.
	rootRef := client.AccessRootResource()
	root, err := rootRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	b := &backend{h: h, client: client, rootRef: rootRef, root: root}
	t.Cleanup(b.release)
	return b
}

// release drops the backend's Resource client, and with it its registrations.
func (b *backend) release() {
	b.rootRef.Release()
	b.client.Release()
}

// wizard registers an ungrouped wizard of family pluginID on the root client.
func (b *backend) wizard(typeID, pluginID, label string) error {
	_, err := wizard.NewSRPCObjectWizardRegistryResourceServiceClient(b.root).RegisterWizard(b.h.ctx, &wizard.RegisterWizardRequest{
		Wizard: &wizard.ObjectWizard{TypeId: typeID, PluginId: pluginID, DisplayName: label},
	})
	return err
}

// quickstartOf registers an ungrouped Quickstart of family pluginID on the root client.
func (b *backend) quickstartOf(id, pluginID, label string) error {
	_, err := quickstart.NewSRPCQuickstartRegistryResourceServiceClient(b.root).RegisterQuickstart(b.h.ctx, &quickstart.RegisterQuickstartRequest{
		Registration: &quickstart.QuickstartRegistration{QuickstartId: id, PluginId: pluginID, Name: label, Description: label, Category: "apps"},
	})
	return err
}

// prepare prepares a generation for the backend's own family and binding,
// returning the client of the generation.
func (b *backend) prepare(t *testing.T, pluginID, instanceKey string) srpc.Client {
	// Prepare the private generation and retain its Resource client.
	t.Helper()
	response, err := plugin_registration.NewSRPCRegistrationServiceClient(b.root).Prepare(b.h.ctx, &plugin_registration.PrepareRequest{
		PluginId: pluginID, ManifestRoot: "m", InstanceKey: instanceKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := b.client.CreateResourceReference(response.GetResourceId())
	t.Cleanup(ref.Release)
	generation, err := ref.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	return generation
}

// activate admits the generation reached through client.
func (b *backend) activate(t *testing.T, generation srpc.Client) {
	t.Helper()
	if _, err := plugin_registration.NewSRPCGenerationServiceClient(generation).Activate(b.h.ctx, &plugin_registration.ActivateRequest{}); err != nil {
		t.Fatal(err)
	}
}

// listed lists the wizards one installation resolves, by type id.
func (h *stampedHarness) listed(t *testing.T, instanceKey string) map[string]string {
	// Read the list the registry resolves for the installation.
	t.Helper()
	list, err := h.wizards.ListWizards(h.ctx, &wizard.ListWizardsRequest{InstanceKey: instanceKey})
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string)
	for _, w := range list.GetWizards() {
		out[w.GetTypeId()] = w.GetDisplayName()
	}
	return out
}

// TestUngroupedSpacePluginsRegisterIndependently drives the real Resource
// protocol as two Space plugin backends that register the same wizard on the
// root client without a prepared generation, then checks that each Space
// resolves its own wizard and neither collides with the other, a global
// backend still registers for every Space, and a released backend hides only
// its own registration.
func TestUngroupedSpacePluginsRegisterIndependently(t *testing.T) {
	// Two backends in distinct Spaces register the same wizard ungrouped.
	h := newStampedHarness(t)
	spaceA := h.connect(t, &bldr_plugin.PluginCaller{PluginId: "colors", BindingKey: "space-a"})
	spaceB := h.connect(t, &bldr_plugin.PluginCaller{PluginId: "colors", BindingKey: "space-b"})
	if err := spaceA.wizard("colors/app", "colors", "A"); err != nil {
		t.Fatalf("Space A registration: %v", err)
	}
	if err := spaceB.wizard("colors/app", "colors", "B"); err != nil {
		t.Fatalf("Space B registration collided with Space A: %v", err)
	}

	// Each Space resolves its own, and neither is global.
	for key, want := range map[string]string{"space-a": "A", "space-b": "B", "space-c": "", "": ""} {
		got, ok := h.listed(t, key)["colors/app"]
		if got != want || ok != (want != "") {
			t.Fatalf("Space %q lists colors/app = %q (%v); want %q", key, got, ok, want)
		}
	}

	// A second ungrouped registration of the same wizard in one Space is a
	// duplicate, as it is without a Space.
	if err := spaceA.wizard("colors/app", "colors", "A again"); err == nil {
		t.Fatal("a Space registered the same wizard twice")
	}

	// Backends outside a Space, with no stamp or no binding, register
	// globally for every Space, and a Space's own wizard still overrides them.
	host := h.connect(t, &bldr_plugin.PluginCaller{PluginId: "spacewave-app", HostSet: true})
	unbound := h.connect(t, &bldr_plugin.PluginCaller{PluginId: "plain"})
	if err := host.wizard("colors/app", "colors", "global"); err != nil {
		t.Fatal(err)
	}
	if err := unbound.wizard("shapes/app", "plain", "global shapes"); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"space-a": "A", "space-b": "B", "space-c": "global", "": "global"} {
		got := h.listed(t, key)
		if got["colors/app"] != want || got["shapes/app"] != "global shapes" {
			t.Fatalf("Space %q resolves colors/app = %q, shapes/app = %q; want %q and the global wizard", key, got["colors/app"], got["shapes/app"], want)
		}
	}

	// Releasing Space A's backend removes only its registration. Watch Space
	// A's wizards until the global default shows through.
	spaceA.release()
	stream, err := wizard.NewSRPCObjectWizardRegistryResourceServiceClient(host.root).WatchWizards(h.ctx, &wizard.WatchWizardsRequest{InstanceKey: "space-a"})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for {
		response, err := stream.Recv()
		if err != nil {
			t.Fatalf("Space A never fell back to the global wizard: %v", err)
		}
		var got string
		for _, w := range response.GetWizards() {
			if w.GetTypeId() == "colors/app" {
				got = w.GetDisplayName()
			}
		}
		if got == "global" {
			break
		}
	}
	if got := h.listed(t, "space-b")["colors/app"]; got != "B" {
		t.Fatalf("Space B lists %q after Space A released; want B", got)
	}
}

// TestUngroupedRegistrationBesidePreparedGeneration checks, in one Space, that a
// prepared generation outranks the global default, that the same family's
// ungrouped registration may coexist with it as an old build does beside a new
// one, and that another family's ungrouped registration cannot take a name the
// prepared generation holds.
func TestUngroupedRegistrationBesidePreparedGeneration(t *testing.T) {
	// Register a global default for every Space.
	h := newStampedHarness(t)
	host := h.connect(t, &bldr_plugin.PluginCaller{PluginId: "spacewave-app", HostSet: true})
	if err := host.wizard("colors/app", "colors", "global"); err != nil {
		t.Fatal(err)
	}

	// Prepare and activate Space A's generation of the colors family.
	colors := h.connect(t, &bldr_plugin.PluginCaller{PluginId: "colors", BindingKey: "space-a"})
	generation := colors.prepare(t, "colors", "space-a")
	if _, err := wizard.NewSRPCObjectWizardRegistryResourceServiceClient(generation).RegisterWizard(h.ctx, &wizard.RegisterWizardRequest{
		Wizard: &wizard.ObjectWizard{TypeId: "colors/app", PluginId: "colors", DisplayName: "prepared"},
	}); err != nil {
		t.Fatal(err)
	}
	colors.activate(t, generation)

	// Space A resolves the prepared wizard and every other Space the global one.
	for key, want := range map[string]string{"space-a": "prepared", "space-b": "global", "": "global"} {
		if got := h.listed(t, key)["colors/app"]; got != want {
			t.Fatalf("Space %q resolves colors/app = %q; want %q", key, got, want)
		}
	}

	// Another family's ungrouped registration of the same name in Space A is
	// refused, so it cannot hijack the prepared generation's wizard.
	other := h.connect(t, &bldr_plugin.PluginCaller{PluginId: "other", BindingKey: "space-a"})
	if err := other.wizard("colors/app", "other", "hijack"); err == nil {
		t.Fatal("a competing plugin family registered over a prepared generation's wizard")
	}
	if got := h.listed(t, "space-a")["colors/app"]; got != "prepared" {
		t.Fatalf("Space A resolves colors/app = %q after the refused hijack; want prepared", got)
	}

	// The colors family's own ungrouped registration coexists with its
	// prepared generation, and Space B is untouched by either.
	if err := colors.wizard("colors/app", "colors", "old build"); err != nil {
		t.Fatalf("same-family ungrouped registration beside its prepared generation: %v", err)
	}
	if got := h.listed(t, "space-b")["colors/app"]; got != "global" {
		t.Fatalf("Space B resolves colors/app = %q; want global", got)
	}
}

// TestUngroupedCallerCannotSpoofAnotherFamily checks that a Space's plugin may
// not register under another plugin family's ID, so it cannot read, replace or
// shadow that family's Quickstart in the Space, while the family's own
// re-registration still replaces in place.
func TestUngroupedCallerCannotSpoofAnotherFamily(t *testing.T) {
	// Register a Quickstart as the victim family in Space A.
	h := newStampedHarness(t)
	victim := h.connect(t, &bldr_plugin.PluginCaller{PluginId: "victim", BindingKey: "space-a"})
	evil := h.connect(t, &bldr_plugin.PluginCaller{PluginId: "evil", BindingKey: "space-a"})
	if err := victim.quickstartOf("shared/q", "victim", "first"); err != nil {
		t.Fatal(err)
	}

	// A bound plugin naming another family is refused, a wizard as well.
	if err := evil.quickstartOf("shared/q", "victim", "spoofed"); err == nil {
		t.Fatal("a plugin registered a Quickstart as another plugin family")
	}
	if err := evil.wizard("victim/app", "victim", "spoofed"); err == nil {
		t.Fatal("a plugin registered a wizard as another plugin family")
	}

	// Under its own ID the name is already held by another family.
	if err := evil.quickstartOf("shared/q", "evil", "taken"); err == nil {
		t.Fatal("a plugin took a Quickstart name another family holds in the Space")
	}
	if got, _ := h.quickstart.LookupRegistration("shared/q", "space-a"); got.GetName() != "first" {
		t.Fatalf("Space A Quickstart = %q after the refused calls; want first", got.GetName())
	}

	// The victim family replaces its own registration in place.
	if err := victim.quickstartOf("shared/q", "victim", "second"); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.quickstart.LookupRegistration("shared/q", "space-a"); got.GetName() != "second" {
		t.Fatalf("Space A Quickstart = %q after its family re-registered; want second", got.GetName())
	}
}
