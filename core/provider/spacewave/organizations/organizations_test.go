package organizations

import (
	"context"
	"errors"
	"slices"
	"testing"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/sirupsen/logrus"
)

// testCloud serves organizations and counts the reads of them.
type testCloud struct {
	// orgs is the served list.
	orgs []*api.OrgResponse
	// info is the served organization.
	info *api.GetOrgResponse
	// invites is the served invite list.
	invites *api.ListOrgInvitesResponse
	// lists, infos and inviteLists count the reads.
	lists, infos, inviteLists int
}

// ListOrganizations serves the list.
func (c *testCloud) ListOrganizations(context.Context) ([]byte, error) {
	c.lists++
	return (&api.ListOrgsResponse{Organizations: c.orgs}).MarshalVT()
}

// GetOrganization serves the organization.
func (c *testCloud) GetOrganization(context.Context, string) ([]byte, error) {
	c.infos++
	return c.info.MarshalVT()
}

// ListOrgInvites serves the invites.
func (c *testCloud) ListOrgInvites(context.Context, string) ([]byte, error) {
	c.inviteLists++
	return c.invites.MarshalVT()
}

// newTestOrganizations builds organizations that read cloud and sync with sync.
func newTestOrganizations(cloud *testCloud, sync func(context.Context, string) error) *Organizations {
	return New(logrus.NewEntry(logrus.New()), Options{
		Client: func() (Client, error) { return cloud, nil },
		Sync:   sync,
	})
}

// requireOrg requires org to equal want.
func requireOrg(t *testing.T, org, want *api.OrgResponse) {
	t.Helper()
	if !org.EqualVT(want) {
		t.Fatalf("organization = %v, want %v", org, want)
	}
}

// TestPublishCreatedUpdatesALoadedList proves a created organization shows
// without a cloud read, and that neither the caller's copy, a returned copy nor a
// list already handed out shares its state.
func TestPublishCreatedUpdatesALoadedList(t *testing.T) {
	// Load two organizations and keep the list a watcher would hold.
	cloud := &testCloud{orgs: []*api.OrgResponse{
		{Id: "org-1", DisplayName: "Old", Role: "org:member", SpaceIds: []string{"old-space"}},
		{Id: "org-2", DisplayName: "Other", Role: "org:owner"},
	}}
	orgs := newTestOrganizations(cloud, nil)
	if err := orgs.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	held, _ := orgs.loadedList()
	changed := orgs.Changed()

	// Replace one and add another, then change the caller's copy.
	want := &api.OrgResponse{Id: "org-1", DisplayName: "Created", Role: "org:owner", SpaceIds: []string{"new-space"}}
	created := want.CloneVT()
	orgs.PublishCreated(created)
	orgs.PublishCreated(&api.OrgResponse{Id: "org-3", Role: "org:member"})
	created.SpaceIds[0] = "changed"
	orgs.Get("org-1").SpaceIds[0] = "changed"

	// The list holds the new organizations, the held one does not, and watchers
	// were woken.
	list, err := orgs.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || cloud.lists != 1 {
		t.Fatalf("list = %v after %d reads, want 3 organizations after 1", list, cloud.lists)
	}
	requireOrg(t, list[0], want)
	if len(held) != 2 || held[0].GetDisplayName() != "Old" {
		t.Fatalf("the list already handed out changed: %v", held)
	}
	select {
	case <-changed:
	default:
		t.Fatal("watchers were not woken")
	}

	// The reads of the loaded list follow it.
	if owned := orgs.Owned(); !slices.Equal(owned, []string{"org-1", "org-2"}) {
		t.Fatalf("owned = %v", owned)
	}
	if owner, ok := orgs.OwnerOf("new-space"); !ok || owner != "org-1" {
		t.Fatalf("owner of new-space = %q, %v", owner, ok)
	}
	if owner, ok := orgs.OwnerOf("old-space"); ok {
		t.Fatalf("old-space is still owned by %q", owner)
	}
}

// TestUnloadedListStaysUnloaded proves neither a created organization nor a
// reload loads a list nobody has read, and the next read gets the cloud's.
func TestUnloadedListStaysUnloaded(t *testing.T) {
	cloud := &testCloud{orgs: []*api.OrgResponse{{Id: "org-1", DisplayName: "Cloud"}, {Id: "org-2"}}}
	orgs := newTestOrganizations(cloud, nil)
	orgs.PublishCreated(&api.OrgResponse{Id: "org-1", DisplayName: "Created"})
	orgs.reloadNow(t.Context())
	if org := orgs.Get("org-1"); org != nil || cloud.lists != 0 {
		t.Fatalf("unloaded list holds %v after %d reads", org, cloud.lists)
	}
	list, err := orgs.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].GetDisplayName() != "Cloud" {
		t.Fatalf("list = %v, want the cloud's", list)
	}
}

// TestReloadRefetchesALoadedList proves a reload runs on the bound context and
// publishes what changed while no event could arrive.
func TestReloadRefetchesALoadedList(t *testing.T) {
	// Load a list, then change the cloud's.
	cloud := &testCloud{orgs: []*api.OrgResponse{{Id: "org-1"}}}
	orgs := newTestOrganizations(cloud, nil)
	if err := orgs.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	cloud.orgs = []*api.OrgResponse{{Id: "org-1", SpaceIds: []string{"space-1"}}}
	orgs.SetContext(t.Context())
	defer orgs.ClearContext()

	// Watch until the reload publishes the new Space.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	orgs.Reload()
	if err := orgs.Watch(ctx, func(list []*api.OrgResponse) {
		if len(list[0].GetSpaceIds()) == 1 {
			cancel()
		}
	}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestQueueSyncRerunsAfterEachChange proves a change during a run replaces it and
// a change once idle runs again.
func TestQueueSyncRerunsAfterEachChange(t *testing.T) {
	// Start each run in order. The first blocks until it is canceled.
	started, finished := make(chan int, 3), make(chan int, 3)
	var runs int
	orgs := newTestOrganizations(&testCloud{}, func(ctx context.Context, orgID string) error {
		if orgID != "org-1" {
			t.Errorf("synced %q", orgID)
		}
		runs++
		run := runs
		started <- run
		defer func() { finished <- run }()
		if run == 1 {
			<-ctx.Done()
		}
		return nil
	})
	orgs.SetContext(t.Context())
	defer orgs.ClearContext()
	expect := func(ch chan int, want int) {
		t.Helper()
		if run := <-ch; run != want {
			t.Fatalf("run = %d, want %d", run, want)
		}
	}

	// Change it during the first run, then after the second finished.
	orgs.QueueSync("")
	orgs.QueueSync("org-1")
	expect(started, 1)
	orgs.QueueSync("org-1")
	expect(started, 2)
	expect(finished, 1)
	expect(finished, 2)
	orgs.QueueSync("org-1")
	expect(started, 3)
}

// TestSnapshotReadsWithTheCurrentClient proves a snapshot is fetched once per
// change with the client current at that time, since a lock revokes the last.
func TestSnapshotReadsWithTheCurrentClient(t *testing.T) {
	// Read a snapshot through the first client and change the copy.
	first := &testCloud{
		orgs:    []*api.OrgResponse{{Id: "org-1", Role: "org:owner"}},
		info:    &api.GetOrgResponse{Id: "org-1", DisplayName: "First"},
		invites: &api.ListOrgInvitesResponse{Invites: []*api.OrgInviteResponse{{Id: "invite-1"}}},
	}
	current, signerErr := first, error(nil)
	orgs := New(logrus.NewEntry(logrus.New()), Options{Client: func() (Client, error) { return current, signerErr }})
	for range 2 {
		snap, err := orgs.Snapshot(t.Context(), "org-1")
		if err != nil {
			t.Fatal(err)
		}
		if snap.Info.GetDisplayName() != "First" || snap.RoleID != "org:owner" || len(snap.Invites.GetInvites()) != 1 {
			t.Fatalf("snapshot = %v", snap)
		}
		snap.Info.DisplayName, snap.Invites.Invites = "changed", nil
	}
	if first.infos != 1 || first.inviteLists != 1 {
		t.Fatalf("reads = %d, %d, want 1, 1", first.infos, first.inviteLists)
	}

	// Without a signer a read fails at once.
	signerErr = errors.New("locked")
	if _, err := orgs.Snapshot(t.Context(), "org-1"); !errors.Is(err, signerErr) {
		t.Fatalf("snapshot while locked = %v, want %v", err, signerErr)
	}

	// The next client serves the refetch. A member reads no invites.
	second := &testCloud{orgs: []*api.OrgResponse{{Id: "org-1", Role: "org:member"}}, info: &api.GetOrgResponse{Id: "org-1", DisplayName: "Second"}}
	current, signerErr = second, nil
	orgs.Invalidate("org-1")
	snap, err := orgs.Snapshot(t.Context(), "org-1")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Info.GetDisplayName() != "Second" || first.infos != 1 || second.inviteLists != 0 {
		t.Fatalf("snapshot = %v with %d reads of the first client", snap, first.infos)
	}
}
