//go:build !skip_e2e && !js

package wasm

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	playwright "github.com/mxschmitt/playwright-go"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	cluster_controller "github.com/s4wave/spacewave/forge/cluster/controller"
	execution_controller "github.com/s4wave/spacewave/forge/execution/controller"
	forge_lib_kvtx "github.com/s4wave/spacewave/forge/lib/kvtx"
	pass_controller "github.com/s4wave/spacewave/forge/pass/controller"
	task_controller "github.com/s4wave/spacewave/forge/task/controller"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// TestSpaceCollectionsPlugin builds Space-stored TypeScript on a real local
// Forge worker, installs it without closing the Space, and uses its custom UI
// from two pages. Each page owns its selection while both observe accepted votes.
func TestSpaceCollectionsPlugin(t *testing.T) {
	// Keep the real browser Session and its mounted Space alive across two pages.
	h := harness(t)
	ctx := t.Context()
	first := h.NewRetainedStatePageSession(t)
	page := first.Page()
	scenario := CreateDriveScenario(t, h, first)
	if err := first.ConnectResources(ctx); err != nil {
		t.Fatal(err)
	}
	mounted := first.mountForgeSpace(ctx, t, scenario.sessionIndex, scenario.spaceID)
	defer mounted.Release()

	// Source files and the build grant are normal accepted World state.
	session, err := first.MountSessionByIdx(ctx, scenario.sessionIndex)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Release()
	info, err := session.GetSessionInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := peer.IDB58Decode(info.GetPeerId())
	if err != nil {
		t.Fatal(err)
	}
	deviceBus, deviceResolver, deviceEngine, devicePeer := mountPluginBuildDevice(t, ctx, session, scenario.spaceID)
	seedColorsProject(t, ctx, mounted.eng, sender, devicePeer)

	// The paired native device owns its World writes and compiler transport.
	const engineID = "collections-browser-build"
	bus, resolver := deviceBus, deviceResolver
	resolver.AddFactory(worker_controller.NewFactory(bus))
	resolver.AddFactory(cluster_controller.NewFactory(bus))
	resolver.AddFactory(task_controller.NewFactory(bus))
	resolver.AddFactory(pass_controller.NewFactory(bus))
	resolver.AddFactory(execution_controller.NewFactory(bus))
	resolver.AddFactory(forge_lib_kvtx.NewFactory(bus))
	for _, factory := range space_exec.BridgeFactories(space_exec.NewDefaultRegistryWithBus(bus)) {
		resolver.AddFactory(factory)
	}
	release, err := bus.AddController(ctx, world.NewEngineController(engineID, deviceEngine), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, workerRef, err := worker_controller.StartControllerWithConfig(ctx, bus,
		worker_controller.NewConfig(engineID, "workers/plugin-build", devicePeer.GetPeerID(), true))
	if err != nil {
		t.Fatal(err)
	}
	defer workerRef.Release()

	// Build and install through the developer's controls while the Space stays open.
	click := func(locator playwright.Locator) {
		t.Helper()
		if err := locator.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(15000)}); err != nil {
			body, _ := page.Locator("body").InnerText()
			t.Fatalf("click: %v\n%s", err, body)
		}
	}
	spaceHash := "#/u/" + strconv.FormatUint(uint64(scenario.sessionIndex), 10) + "/so/" + scenario.spaceID + "/-/"
	NavigateHash(t, h, page, spaceHash+"projects/colors/-/view.tsx")
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Edit", Exact: new(true)}))
	editor := page.GetByRole("textbox", playwright.PageGetByRoleOptions{Name: "File contents", Exact: new(true)})
	source, err := editor.InputValue()
	if err != nil {
		t.Fatal(err)
	}
	if err := editor.Fill(strings.ReplaceAll(source, "Pick a color.", "Choose a color.")); err != nil {
		t.Fatal(err)
	}
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Save", Exact: new(true)}))
	if err := page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Edit", Exact: new(true)}).WaitFor(); err != nil {
		t.Fatalf("the file was not saved: %v", err)
	}

	// The builder reads the edited, accepted source through the selected Device.
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Open shared object menu", Exact: new(true)}))
	click(spaceSettingsLens(page))
	click(page.Locator("summary").Filter(playwright.LocatorFilterOptions{HasText: "Build a TypeScript plugin"}))
	for label, value := range map[string]string{"Source folder": "projects/colors", "Build device": "devices/plugin-build"} {
		click(page.GetByRole("combobox", playwright.PageGetByRoleOptions{Name: label, Exact: new(true)}))
		click(page.GetByRole("option").Filter(playwright.LocatorFilterOptions{HasText: value}))
	}
	if err := page.GetByLabel("Plugin manifest ID", playwright.PageGetByLabelOptions{Exact: new(true)}).Fill("space-colors"); err != nil {
		t.Fatal(err)
	}
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Build", Exact: new(true)}))

	// Open the second Space during compilation so it observes the installation
	// and custom ObjectType registration without reloading its existing client.
	var other playwright.Page
	if os.Getenv("E2E_WASM_FRONTEND_DEVELOPMENT") != "true" {
		other = h.NewRetainedStatePageSession(t).Page()
		NavigateHash(t, h, other, spaceHash)
	}

	// A build that succeeds installs the plugin.
	installed := page.GetByText("space-colors installed. Its status appears in the installed list.", playwright.PageGetByTextOptions{Exact: new(true)})
	if err := installed.WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(60000)}); err != nil {
		body, _ := page.Locator("body").InnerText()
		t.Fatalf("build did not finish: %v\n%s", err, body)
	}

	// The installation pins the artifact before the plugin creates its typed object.
	settings, err := space_world.LookupSpaceSettingsBody(ctx, mounted.engWs)
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.GetPluginInstallations()["space-colors"].GetManifestKeys()) != 1 {
		t.Fatal("installation did not retain its exact manifest")
	}

	// The build is not part of the release, so it runs only once this device's
	// person allows it.
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Allow space-colors", Exact: new(true)}))
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Create Color votes", Exact: new(true)}))
	if err := page.WaitForURL("**/-/colors", playwright.PageWaitForURLOptions{Timeout: playwright.Float(15000)}); err != nil {
		body, _ := page.Locator("body").InnerText()
		t.Fatalf("create Colors object: %v\n%s", err, body)
	}
	if os.Getenv("E2E_WASM_FRONTEND_DEVELOPMENT") == "true" {
		checkColorsLivePreview(t, page, click)
		return
	}

	// The Space menu can remain mounted after navigating to the new object.
	closeMenu := page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Close shared object menu", Exact: new(true)})
	if visible, _ := closeMenu.IsVisible(); visible {
		click(closeMenu)
	}
	if err := page.GetByText("Choose a color. Every vote is shared with this Space.", playwright.PageGetByTextOptions{Exact: new(true)}).WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(15000)}); err != nil {
		body, _ := page.Locator("body").InnerText()
		t.Fatalf("custom viewer: %v\n%s", err, body)
	}

	// Votes converge across pages while React selection remains local to each viewer.
	NavigateHash(t, h, other, spaceHash+"colors")
	blue := page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Ocean blue · 0", Exact: new(true)})
	if err := blue.WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatal(err)
	}
	green := other.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Sea glass · 0", Exact: new(true)})
	if err := green.WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(15000)}); err != nil {
		t.Fatal(err)
	}
	click(blue)
	click(green)
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Vote for Ocean blue", Exact: new(true)}))
	if err := other.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Ocean blue · 1", Exact: new(true)}).WaitFor(); err != nil {
		t.Fatal(err)
	}
	if pressed, err := green.GetAttribute("aria-pressed"); err != nil || pressed != "true" {
		t.Fatalf("remote vote changed personal selection: %q, %v", pressed, err)
	}
	click(other.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Vote for Sea glass", Exact: new(true)}))
	if err := page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Sea glass · 1", Exact: new(true)}).WaitFor(); err != nil {
		t.Fatal(err)
	}

	// A new viewer reads the accepted records after its previous resources close.
	if _, err := other.Reload(); err != nil {
		t.Fatal(err)
	}
	if err := other.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Ocean blue · 1", Exact: new(true)}).WaitFor(); err != nil {
		t.Fatal(err)
	}
}

// seedColorsProject registers the local worker and copies the shipped example
// into an ordinary Space UnixFS object before the developer opens the build UI.
func seedColorsProject(t *testing.T, ctx context.Context, engine world.Engine, sender peer.ID, devicePeer peer.Peer) {
	// Publish the example and its compiler configuration in one source transaction.
	t.Helper()
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Create the source filesystem object.
	const sourceKey = "projects/colors"
	_, _, err = unixfs_world.FsInit(ctx, tx, sender, sourceKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Copy only app.ts and view.tsx with no project file, no package.json, and no import rewriting.
	files := make(map[string][]byte, 2)
	for _, name := range []string{"app.ts", "view.tsx"} {
		data, err := os.ReadFile(filepath.Join("../../plugin/colors", name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = data
	}

	// Write the files into the source object.
	object, err := world.MustGetObject(ctx, tx, sourceKey)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(object)
	for name, data := range files {
		_, _, err := unixfs_world.FsMknodWithContent(ctx, tx, object, sender, unixfs_world.FSType_FSType_FS_NODE,
			[]string{name}, unixfs.NewFSCursorNodeType_File(), int64(len(data)), bytes.NewReader(data), 0o644, time.Now())
		if err != nil {
			t.Fatal(err)
		}
	}

	// Grant the disposable Session's worker access through the Device capability.
	// Its peer ID names the whole key bundle, so the keypair must carry it.
	deviceKey, err := devicePeer.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bundled, ok := deviceKey.(peer.BundlePrivKey)
	if !ok {
		t.Fatalf("device key %T carries no key bundle", deviceKey)
	}
	keypair, err := identity.NewKeypairWithBundle(bundled.GetKeyBundle(), "", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Create the worker for the device key.
	_, _, err = forge_worker.CreateWorker(ctx, tx, "workers/plugin-build", "plugin-builder", []*identity.Keypair{keypair}, sender)
	if err != nil {
		t.Fatal(err)
	}

	// Schedule the worker through a cluster that the device leads.
	const clusterKey = "clusters/plugin-build"
	_, _, err = forge_cluster.CreateCluster(ctx, tx, clusterKey, "plugin-build", devicePeer.GetPeerID(), sender)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = forge_cluster.AssignWorkerToCluster(ctx, tx, clusterKey, "workers/plugin-build", sender)
	if err != nil {
		t.Fatal(err)
	}

	// Publish the device that offers the worker capability.
	device := &s4wave_device.Device{
		PeerId: devicePeer.GetPeerID().String(), Label: "Local plugin builder",
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*s4wave_device.DeviceCapability{{
			Id: "worker", Kind: s4wave_device.DeviceCapabilityKindForgeWorker,
			State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			Link:  &s4wave_device.DeviceCapabilityLink{ObjectKey: "workers/plugin-build", TypeId: forge_worker.WorkerTypeID},
			Policy: &s4wave_device.DeviceCapabilityPolicy{
				LocalPolicyRef: "plugin-builder", GrantPolicyRef: "space/plugin-builder",
				LocalState: s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
				GrantState: s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
			},
		}},
	}
	_, _, err = world.AccessWorldObject(ctx, tx, "devices/plugin-build", true, func(cursor *block.Cursor) error {
		cursor.SetBlock(device, true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, tx, "devices/plugin-build", s4wave_device.DeviceTypeID); err != nil {
		t.Fatal(err)
	}

	// Commit the source transaction.
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// checkColorsLivePreview saves source through the workbench without losing the
// custom viewer's local selection or replacing its installed backend.
func checkColorsLivePreview(t *testing.T, page playwright.Page, click func(playwright.Locator)) {
	t.Helper()
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Edit with live preview", Exact: new(true)}))
	if err := page.GetByText("Live preview connected. Save a source file to apply its changes.", playwright.PageGetByTextOptions{Exact: new(true)}).WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(25000)}); err != nil {
		body, _ := page.Locator("body").InnerText()
		t.Fatalf("preview startup: %v\n%s", err, body)
	}
	values := []string{"colors"}
	if _, err := page.GetByLabel("Preview object", playwright.PageGetByLabelOptions{Exact: new(true)}).SelectOption(playwright.SelectOptionValues{Values: &values}); err != nil {
		t.Fatal(err)
	}
	preview := page.GetByRole("region", playwright.PageGetByRoleOptions{Name: "Plugin preview"})
	click(preview.GetByRole("button", playwright.LocatorGetByRoleOptions{Name: "Ocean blue · 0", Exact: new(true)}))
	sourcePane := page.GetByRole("region", playwright.PageGetByRoleOptions{Name: "Plugin source"})
	if err := sourcePane.GetByText("view.tsx", playwright.LocatorGetByTextOptions{Exact: new(true)}).Dblclick(); err != nil {
		t.Fatal(err)
	}
	click(sourcePane.GetByRole("button", playwright.LocatorGetByRoleOptions{Name: "Edit", Exact: new(true)}))
	editor := sourcePane.GetByRole("textbox", playwright.LocatorGetByRoleOptions{Name: "File contents"})
	source, err := editor.InputValue()
	if err != nil {
		t.Fatal(err)
	}
	if err := editor.Fill(strings.ReplaceAll(source, "Choose a color.", "Live colors.")); err != nil {
		t.Fatal(err)
	}
	click(sourcePane.GetByRole("button", playwright.LocatorGetByRoleOptions{Name: "Save", Exact: new(true)}))
	if err := preview.GetByText("Live colors. Every vote is shared with this Space.", playwright.LocatorGetByTextOptions{Exact: new(true)}).WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(15000)}); err != nil {
		body, _ := page.Locator("body").InnerText()
		t.Fatalf("preview did not apply the source edit: %v\n%s", err, body)
	}
	if pressed, err := preview.GetByRole("button", playwright.LocatorGetByRoleOptions{Name: "Ocean blue · 0", Exact: new(true)}).GetAttribute("aria-pressed"); err != nil || pressed != "true" {
		t.Fatalf("source edit reset selection: %q, %v", pressed, err)
	}
	click(preview.GetByRole("button", playwright.LocatorGetByRoleOptions{Name: "Vote for Ocean blue", Exact: new(true)}))
	if err := preview.GetByRole("button", playwright.LocatorGetByRoleOptions{Name: "Ocean blue · 1", Exact: new(true)}).WaitFor(); err != nil {
		t.Fatal(err)
	}
}
