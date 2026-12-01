//go:build !skip_e2e && !js

package wasm

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	playwright "github.com/mxschmitt/playwright-go"
	"github.com/s4wave/spacewave/core/sobject"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// scenePlaceSeen records on the page whether a Place press was ever shown,
// so the test catches a Place that appears between its own reads.
const scenePlaceSeen = `(() => {
	if (globalThis.__placeSeen !== undefined) return
	globalThis.__placeSeen = false
	const check = () => {
		for (const b of document.querySelectorAll('button')) {
			if (b.textContent.trim() === 'Place') globalThis.__placeSeen = true
		}
	}
	new MutationObserver(check).observe(document, { subtree: true, childList: true, characterData: true })
	check()
})()`

// scenePage drives one browser page's Scene.
type scenePage struct {
	t    *testing.T
	name string
	page playwright.Page
}

// fail ends the test with the page's text.
func (p *scenePage) fail(format string, args ...any) {
	p.t.Helper()
	body, _ := p.page.Locator("body").InnerText()
	p.t.Fatalf("%s: "+format+"\n%s", append(append([]any{p.name}, args...), body)...)
}

// button returns the press named exactly name.
func (p *scenePage) button(name string) playwright.Locator {
	return p.page.GetByRole("button", playwright.PageGetByRoleOptions{Name: name, Exact: new(true)})
}

// click presses locator.
func (p *scenePage) click(locator playwright.Locator) {
	p.t.Helper()
	if err := locator.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(30000)}); err != nil {
		p.fail("click: %v", err)
	}
}

// visible waits up to timeout for locator to show.
func (p *scenePage) visible(locator playwright.Locator, what string, timeout time.Duration) {
	p.t.Helper()
	err := locator.WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(float64(timeout.Milliseconds()))})
	if err != nil {
		p.fail("%s never shown: %v", what, err)
	}
}

// gone waits up to timeout for locator to leave the page.
func (p *scenePage) gone(locator playwright.Locator, what string, timeout time.Duration) {
	p.t.Helper()
	err := locator.WaitFor(playwright.LocatorWaitForOptions{
		State:   playwright.WaitForSelectorStateDetached,
		Timeout: playwright.Float(float64(timeout.Milliseconds())),
	})
	if err != nil {
		p.fail("%s still shown: %v", what, err)
	}
}

// placed returns the entry for label in the Placed things list.
func (p *scenePage) placed(label string) playwright.Locator {
	return p.page.GetByRole("list", playwright.PageGetByRoleOptions{Name: "Placed things"}).
		GetByText(label, playwright.LocatorGetByTextOptions{Exact: new(true)})
}

// openPlaced opens the Placed things list.
func (p *scenePage) openPlaced() {
	p.t.Helper()
	p.click(p.button("Placed things"))
	list := p.page.GetByRole("list", playwright.PageGetByRoleOptions{Name: "Placed things"})
	p.visible(list.Or(p.page.GetByText("Place puts things in this room.")).First(), "the placed things list", 30*time.Second)
}

// newTag makes a tag36h11 tag numbered id, 100 mm on its edge, and leaves
// the gizmo open over the room.
func (p *scenePage) newTag(id int) {
	p.t.Helper()
	p.click(p.button("Place"))
	p.click(p.page.GetByRole("list", playwright.PageGetByRoleOptions{Name: "Things to place"}).
		GetByRole("button", playwright.LocatorGetByRoleOptions{Name: "New tag", Exact: new(true)}))
	form := p.page.GetByRole("form", playwright.PageGetByRoleOptions{Name: "New tag"})
	if err := form.GetByLabel("Number").Fill(strconv.Itoa(id)); err != nil {
		p.fail("fill number: %v", err)
	}
	if err := form.GetByLabel("Black square edge, mm").Fill("100"); err != nil {
		p.fail("fill size: %v", err)
	}
	p.click(form.GetByRole("button", playwright.LocatorGetByRoleOptions{Name: "Create and place", Exact: new(true)}))
	p.visible(p.button("Drop here"), "the gizmo", 60*time.Second)
}

// saved waits until the last placement is written and Place returns.
func (p *scenePage) saved() {
	p.t.Helper()
	p.gone(p.button("Drop here"), "the gizmo", 30*time.Second)
	p.visible(p.button("Place"), "Place after saving", 60*time.Second)
}

// TestScenePlacesThingsAcrossAccounts is Phase 2's two-account check. A
// writer and a reader from different local accounts open one Scene. The
// writer places three tags and the reader's list shows each with no reload,
// while the reader is never shown Place. The reader is then raised to
// writer, and both place at once, keeping both placements. Before that, a
// placement whose write the page fails offers Retry save and Discard, and
// Retry save lands it. Last, the owner removes the second writer while its
// gizmo is open, which closes the tool, and a second invite offers it Place
// again without a reload.
//
// SPACEWAVE_SCENE_SPLAT names the room splat GLB, as in
// TestSceneOpensRoomSplat.
func TestScenePlacesThingsAcrossAccounts(t *testing.T) {
	splatPath := os.Getenv("SPACEWAVE_SCENE_SPLAT")
	if splatPath == "" {
		t.Skip("set SPACEWAVE_SCENE_SPLAT to a splat GLB to run the Scene check")
	}
	splat, err := os.ReadFile(splatPath)
	if err != nil {
		t.Fatal(err)
	}

	// The writer's Space holds the room splat.
	h := harness(t)
	ctx := t.Context()
	writerSess := h.NewRetainedStatePageSession(t)
	scenario := CreateDriveScenario(t, h, writerSess)
	if err := writerSess.ConnectResources(ctx); err != nil {
		t.Fatal(err)
	}
	mounted := writerSess.mountForgeSpace(ctx, t, scenario.sessionIndex, scenario.spaceID)
	defer func() { mounted.Release() }()
	sender := sceneSessionPeer(t, ctx, writerSess, scenario.sessionIndex)
	seedSceneFiles(t, ctx, mounted.eng, sender, map[string][]byte{"room.glb": splat})
	if err := h.SettleProjectManifest("spacewave-scene"); err != nil {
		t.Fatal(err)
	}
	writer := &scenePage{t: t, name: "writer", page: writerSess.Page()}

	// The writer adds the Scenes plugin, creates a Scene and shows the room.
	spaceHash := "#/u/" + strconv.FormatUint(uint64(scenario.sessionIndex), 10) + "/so/" + scenario.spaceID + "/-/"
	NavigateHash(t, h, writer.page, spaceHash)
	writer.click(writer.button("Open shared object menu"))
	writer.click(writer.button("Plugins"))
	writer.click(writer.button("Add plugin"))
	writer.click(writer.page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Scenes"}))
	writer.click(writer.button("Close shared object menu"))
	writer.click(writer.page.GetByLabel("Create new object", playwright.PageGetByLabelOptions{Exact: new(true)}))
	writer.click(writer.page.GetByRole("option").Filter(playwright.LocatorFilterOptions{HasText: "A 3D view of a room splat"}))
	if err := writer.page.WaitForURL("**/-/scene-*", playwright.PageWaitForURLOptions{Timeout: playwright.Float(60000)}); err != nil {
		t.Fatalf("Scene route: %v (at %s)", err, writer.page.URL())
	}
	sceneKey := writer.page.URL()[strings.Index(writer.page.URL(), "/-/")+3:]
	writer.click(writer.button("Choose splat"))
	writer.click(writer.page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "splats/room.glb"}))
	waitSceneShown(t, writer.page)
	writer.visible(writer.button("Place"), "the writer's Place", time.Minute)

	// A second local account joins the Space as a reader.
	ownerSDK, err := writerSess.MountSessionByIdx(ctx, scenario.sessionIndex)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerSDK.Release()
	readerSess := h.NewCleanSession(t)
	readerSDK, readerIdx := mountFreshLocalSession(ctx, t, readerSess)
	defer readerSDK.Release()
	before := spaceParticipantPeers(ctx, t, ownerSDK, scenario.spaceID)
	joinSpaceAs(ctx, t, ownerSDK, readerSDK, scenario.spaceID, sobject.SOParticipantRole_SOParticipantRole_READER)
	var joined []string
	for _, id := range spaceParticipantPeers(ctx, t, ownerSDK, scenario.spaceID) {
		if !slices.Contains(before, id) {
			joined = append(joined, id)
		}
	}
	if len(joined) == 0 {
		t.Fatal("the join added no participant peer")
	}

	// The reader opens the same Scene and watches its placed things.
	reader := &scenePage{t: t, name: "reader", page: readerSess.Page()}
	if err := reader.page.AddInitScript(playwright.Script{Content: new(scenePlaceSeen)}); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.page.Evaluate(scenePlaceSeen); err != nil {
		t.Fatal(err)
	}
	NavigateHash(t, h, reader.page, "#/u/"+strconv.FormatUint(uint64(readerIdx), 10)+"/so/"+scenario.spaceID+"/-/"+sceneKey)
	waitSceneShown(t, reader.page)
	reader.openPlaced()

	// Each tag the writer places reaches the reader's list with no reload.
	for id := 1; id <= 3; id++ {
		writer.newTag(id)
		placedAt := time.Now()
		writer.click(writer.button("Drop here"))
		writer.saved()
		label := "tag36h11 #" + strconv.Itoa(id)
		reader.visible(reader.placed(label), label+" on the reader", time.Minute)
		t.Logf("%s reached the reader %s after Drop here", label, time.Since(placedAt).Round(time.Millisecond))
	}
	// A placement whose write fails offers Retry save and Discard, and
	// Retry save lands it.
	writer.newTag(4)
	if _, err := writer.page.Evaluate(`() => { globalThis.__swWorldWriteFaults = 1 }`); err != nil {
		t.Fatal(err)
	}
	writer.click(writer.button("Drop here"))
	writer.visible(writer.button("Retry save"), "Retry save after a failed write", time.Minute)
	writer.visible(writer.button("Discard"), "Discard after a failed write", time.Minute)
	writer.click(writer.button("Retry save"))
	writer.gone(writer.button("Retry save"), "Retry save", time.Minute)
	writer.visible(writer.button("Place"), "Place after the retried save", time.Minute)
	reader.visible(reader.placed("tag36h11 #4"), "the retried tag on the reader", time.Minute)

	seen, err := reader.page.Evaluate(`() => globalThis.__placeSeen`)
	if err != nil {
		t.Fatal(err)
	}
	if seen != false {
		t.Fatalf("the reader was shown Place (seen = %v)", seen)
	}

	// Raised to writer by a second invite, the reader is offered Place.
	joinSpaceAs(ctx, t, ownerSDK, readerSDK, scenario.spaceID, sobject.SOParticipantRole_SOParticipantRole_WRITER)
	reader.visible(reader.button("Place"), "the raised reader's Place", time.Minute)

	// Both writers drop a tag at once, and both placements stay.
	writer.newTag(10)
	reader.newTag(11)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, p := range []*scenePage{writer, reader} {
		wg.Go(func() {
			errs[i] = p.button("Drop here").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(30000)})
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("drop %d: %v", i, err)
		}
	}
	writer.saved()
	reader.saved()
	for _, p := range []*scenePage{writer, reader} {
		p.openPlaced()
		for _, label := range []string{"tag36h11 #10", "tag36h11 #11"} {
			p.visible(p.placed(label), label+" on the "+p.name, time.Minute)
		}
	}

	// Removing the second writer while its gizmo is open closes the tool.
	reader.newTag(12)
	if _, err := ownerSDK.RemoveSpaceParticipants(ctx, scenario.spaceID, joined); err != nil {
		t.Fatalf("remove the reader: %v", err)
	}
	reader.gone(reader.button("Drop here"), "the removed writer's gizmo", time.Minute)
	reader.gone(reader.button("Place"), "the removed writer's Place", time.Minute)

	// Invited again, the removed writer is offered Place without a reload.
	joinSpaceAs(ctx, t, ownerSDK, readerSDK, scenario.spaceID, sobject.SOParticipantRole_SOParticipantRole_WRITER)
	reader.visible(reader.button("Place"), "the re-invited writer's Place", time.Minute)
}

// spaceParticipantPeers lists the Space's participant peer IDs.
func spaceParticipantPeers(ctx context.Context, t *testing.T, sess *s4wave_session.Session, spaceID string) []string {
	t.Helper()
	participants, err := sess.ListSpaceParticipants(ctx, spaceID)
	if err != nil {
		t.Fatalf("list participants: %v", err)
	}
	ids := make([]string, 0, len(participants))
	for _, p := range participants {
		ids = append(ids, p.GetPeerId())
	}
	return ids
}

// joinSpaceAs has owner invite joiner to the Space at role, and joiner
// redeem the invite. A local join needs the owner online over the
// signaling link, which can lag the invite, so it retries while the join
// reports the owner unreachable.
func joinSpaceAs(
	ctx context.Context,
	t *testing.T,
	owner, joiner *s4wave_session.Session,
	spaceID string,
	role sobject.SOParticipantRole,
) {
	t.Helper()
	invite, err := owner.CreateSpaceInvite(ctx, &s4wave_session.CreateSpaceInviteRequest{
		SpaceId: spaceID,
		Role:    role,
		MaxUses: 1,
	})
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for {
		resp, err := joiner.JoinSpaceViaInvite(ctx, &s4wave_session.JoinSpaceViaInviteRequest{
			InviteMessage: invite.GetInviteMessage(),
		})
		if err != nil {
			t.Fatalf("join as %v: %v", role, err)
		}
		switch resp.GetResult() {
		case s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_ACCEPTED:
			return
		case s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_OWNER_MUST_BE_ONLINE:
			select {
			case <-ctx.Done():
				t.Fatalf("join as %v: the owner stayed unreachable", role)
			case <-time.After(2 * time.Second):
			}
		default:
			t.Fatalf("join as %v: %v", role, resp.GetResult())
		}
	}
}
