package mailbox

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/aperturerobotics/util/backoff"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/sirupsen/logrus"
)

// decision is one decision a testOwner recorded.
type decision struct {
	// entryID is the decided entry.
	entryID int64
	// accept is the decision.
	accept bool
}

// testOwner owns Spaces whose mailboxes the test fills.
type testOwner struct {
	// admit answers Admit.
	admit func(entry *api.MailboxEntry, conditional bool) (bool, error)
	// fetching runs during each fetch, after the mailbox was read.
	fetching func()

	// mtx guards the fields below.
	mtx sync.Mutex
	// readOnly refuses every decision.
	readOnly bool
	// pending is what the cloud holds.
	pending []*api.MailboxEntry
	// fetches counts the reads.
	fetches int
	// decisions records what was settled.
	decisions []decision
}

// CanDecide reports whether the owner is writable.
func (o *testOwner) CanDecide() bool {
	o.mtx.Lock()
	defer o.mtx.Unlock()
	return !o.readOnly
}

// FetchPending returns the cloud's entries.
func (o *testOwner) FetchPending(context.Context, string) ([]*api.MailboxEntry, error) {
	// Read the entries, then let the test act before the reply arrives.
	o.mtx.Lock()
	o.fetches++
	entries := append([]*api.MailboxEntry(nil), o.pending...)
	o.mtx.Unlock()
	if o.fetching != nil {
		o.fetching()
	}
	return entries, nil
}

// Admit answers with the test's admit.
func (o *testOwner) Admit(_ context.Context, _ string, entry *api.MailboxEntry, conditional bool) (bool, error) {
	return o.admit(entry, conditional)
}

// Settle records the decision.
func (o *testOwner) Settle(_ context.Context, _ string, entryID int64, accept bool) error {
	o.mtx.Lock()
	defer o.mtx.Unlock()
	o.decisions = append(o.decisions, decision{entryID: entryID, accept: accept})
	return nil
}

// set replaces what the cloud holds.
func (o *testOwner) set(entries ...*api.MailboxEntry) {
	o.mtx.Lock()
	defer o.mtx.Unlock()
	o.pending = entries
}

// newTestMailbox builds a mailbox that decides nothing until SetContext.
func newTestMailbox(owner *testOwner) *Mailbox {
	return New(logrus.NewEntry(logrus.New()), owner, &backoff.Backoff{})
}

// pendingEntry returns an undecided entry.
func pendingEntry(id int64) *api.MailboxEntry {
	return &api.MailboxEntry{Id: id, InviteId: "invite", PeerId: "peer", Status: "pending"}
}

// requireEntries checks the IDs a read of the Space returns.
func requireEntries(t *testing.T, m *Mailbox, want ...int64) {
	t.Helper()
	entries, err := m.Pending(t.Context(), "space")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(want) {
		t.Fatalf("pending = %v, want %v", entries, want)
	}
	for i, entry := range entries {
		if entry.GetId() != want[i] {
			t.Fatalf("pending = %v, want %v", entries, want)
		}
	}
}

// TestPendingReadsOnceUntilInvalidated proves events keep a read list current
// without another read, and that a reconnect reads it again.
func TestPendingReadsOnceUntilInvalidated(t *testing.T) {
	// Read once, then follow events.
	owner := &testOwner{readOnly: false}
	owner.set(pendingEntry(1))
	m := newTestMailbox(owner)
	requireEntries(t, m, 1)
	m.Receive("space", pendingEntry(2), 10)
	requireEntries(t, m, 1, 2)
	m.Receive("space", &api.MailboxEntry{Id: 1, Status: "accepted"}, 11)
	requireEntries(t, m, 2)
	if owner.fetches != 1 {
		t.Fatalf("fetches = %d, want 1", owner.fetches)
	}

	// Ignore an event older than the one applied.
	m.Receive("space", &api.MailboxEntry{Id: 2, Status: "rejected"}, 9)
	requireEntries(t, m, 2)

	// Read again after a gap.
	owner.set(pendingEntry(3))
	m.Invalidate()
	requireEntries(t, m, 3)
}

// TestEventDoesNotCompleteTheList proves an event that arrives before the first
// read, or after a reconnect, does not hide the entries the cloud holds.
func TestEventDoesNotCompleteTheList(t *testing.T) {
	// Receive one of two entries before any read.
	owner := &testOwner{}
	owner.set(pendingEntry(1), pendingEntry(2))
	m := newTestMailbox(owner)
	m.Receive("space", pendingEntry(2), 1)
	requireEntries(t, m, 1, 2)

	// Receive one of three after the socket reconnected.
	owner.set(pendingEntry(1), pendingEntry(2), pendingEntry(3))
	m.Invalidate()
	m.Receive("space", pendingEntry(3), 2)
	requireEntries(t, m, 1, 2, 3)
}

// TestEventDuringReadIsKept proves a read that an event overtook does not
// replace the newer entries.
func TestEventDuringReadIsKept(t *testing.T) {
	// Withdraw the entry after the first read saw it.
	owner := &testOwner{}
	owner.set(pendingEntry(1))
	m := newTestMailbox(owner)
	owner.fetching = func() {
		owner.fetching = nil
		owner.set()
		m.Receive("space", &api.MailboxEntry{Id: 1, Status: "withdrawn"}, 5)
	}
	requireEntries(t, m)
	if owner.fetches != 2 {
		t.Fatalf("fetches = %d, want 2", owner.fetches)
	}
}

// TestReadOnlyAccountSeesNoEntries proves an account that lost its access
// neither shows nor reads entries, and reads them again once it is back.
func TestReadOnlyAccountSeesNoEntries(t *testing.T) {
	// Hold an entry, then lose access.
	owner := &testOwner{}
	owner.set(pendingEntry(1))
	m := newTestMailbox(owner)
	requireEntries(t, m, 1)
	owner.readOnly = true
	requireEntries(t, m)
	if got := m.Snapshot("space"); len(got) != 0 {
		t.Fatalf("snapshot = %v, want none", got)
	}

	// Regain it.
	owner.readOnly = false
	requireEntries(t, m, 1)
	if owner.fetches != 2 {
		t.Fatalf("fetches = %d, want 2", owner.fetches)
	}
}

// TestReceivedEntryIsDecidedByItsInvite proves each outcome of an invite's
// conditions reaches the cloud as the right decision.
func TestReceivedEntryIsDecidedByItsInvite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Admit entry 1, leave 2 waiting and refuse 3.
		owner := &testOwner{admit: func(entry *api.MailboxEntry, conditional bool) (bool, error) {
			if !conditional {
				t.Error("a received entry skipped its invite's conditions")
			}
			switch entry.GetId() {
			case 1:
				return true, nil
			case 2:
				return false, nil
			default:
				return false, &InvalidEntryError{Err: errors.New("refused")}
			}
		}}
		m := newTestMailbox(owner)
		m.SetContext(t.Context())
		defer m.ClearContext()

		// Receive them one at a time.
		for id := range int64(3) {
			m.Receive("space", pendingEntry(id+1), id+1)
			synctest.Wait()
		}

		// Expect one accept, one reject and one entry left.
		want := []decision{{entryID: 1, accept: true}, {entryID: 3, accept: false}}
		if len(owner.decisions) != 2 || owner.decisions[0] != want[0] || owner.decisions[1] != want[1] {
			t.Fatalf("decisions = %v, want %v", owner.decisions, want)
		}
		if left := m.Snapshot("space"); len(left) != 1 || left[0].GetId() != 2 {
			t.Fatalf("left = %v, want entry 2", left)
		}
	})
}

// TestDecideRecordsNothingWhenAdmissionFails proves a failed accept leaves the
// entry pending, even one a received event would have rejected.
func TestDecideRecordsNothingWhenAdmissionFails(t *testing.T) {
	// Refuse the accept, then reject on the owner's word.
	refused := &InvalidEntryError{Err: errors.New("invite expired")}
	owner := &testOwner{admit: func(*api.MailboxEntry, bool) (bool, error) { return false, refused }}
	owner.set(pendingEntry(1))
	m := newTestMailbox(owner)
	if err := m.Decide(t.Context(), "space", 1, true); !errors.Is(err, refused.Err) {
		t.Fatalf("accept error = %v, want %v", err, refused)
	}
	requireEntries(t, m, 1)
	if err := m.Decide(t.Context(), "space", 1, false); err != nil {
		t.Fatal(err)
	}
	requireEntries(t, m)
	if len(owner.decisions) != 1 || owner.decisions[0].accept {
		t.Fatalf("decisions = %v, want one reject", owner.decisions)
	}
}

// TestWaitDecisionReturnsOnceDecided proves the sender of a request sees the
// decision the cloud announces.
func TestWaitDecisionReturnsOnceDecided(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Wait on a sent request.
		m := newTestMailbox(&testOwner{})
		request := Request{SpaceID: "space", InviteID: "invite", PeerID: "peer"}
		m.SetRequestStatus(request, "pending")
		got := make(chan string, 1)
		go func() {
			status, err := m.WaitDecision(t.Context(), request)
			if err != nil {
				t.Error(err)
			}
			got <- status
		}()

		// Announce another peer's decision, then ours.
		m.Receive("space", &api.MailboxEntry{Id: 1, InviteId: "invite", PeerId: "other", Status: "rejected"}, 1)
		synctest.Wait()
		if len(got) != 0 {
			t.Fatal("another peer's decision ended the wait")
		}
		m.Receive("space", &api.MailboxEntry{Id: 2, InviteId: "invite", PeerId: "peer", Status: "accepted"}, 2)
		if status := <-got; status != "accepted" {
			t.Fatalf("status = %q, want accepted", status)
		}
	})
}
