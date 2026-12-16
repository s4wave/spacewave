//go:build !js

package spacewave_cli

import (
	"testing"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
	core_session "github.com/s4wave/spacewave/core/session"
)

// TestSetServedSpaceRecordsSessionIdentity checks that listing a Space as
// served records the identity of its session beside the index, replaces an
// earlier entry for the Space, and passes the policy validation that guards
// the policy file.
func TestSetServedSpaceRecordsSessionIdentity(t *testing.T) {
	// List a Space through a session, then list it again through another.
	policy := &device_policy.DevicePolicy{}
	first := sessionIdentity{accountID: "account-a", sessionID: "session-a"}
	second := sessionIdentity{accountID: "account-b", sessionID: "session-b"}
	setServedSpace(policy, "space-1", 2, first)
	setServedSpace(policy, "space-1", 3, second)

	// Require one entry that names the later session and its index.
	if len(policy.GetServedSpace()) != 1 {
		t.Fatalf("served spaces = %+v, want one entry", policy.GetServedSpace())
	}
	served := policy.GetServedSpace()[0]
	if servedSessionIdentity(served) != second || served.GetSessionIndex() != 3 || !served.HasSessionIdentity() {
		t.Fatalf("served space = %+v, want %+v at index 3", served, second)
	}

	// The policy file accepts the entry.
	if err := device_policy.Validate(policy); err != nil {
		t.Fatal(err)
	}
}

// TestFindServedSession checks how a served Space finds its session in the
// session list. An entry with an identity follows its session when earlier
// sessions leave and the index shifts. When the session itself leaves, the
// entry reports it gone even though another session now holds the recorded
// index. A legacy entry that has only an index still resolves by that index,
// and is gone when the index is empty.
func TestFindServedSession(t *testing.T) {
	// Record a Space through the session at index 2.
	id := sessionIdentity{accountID: "account", sessionID: "session"}
	policy := &device_policy.DevicePolicy{}
	setServedSpace(policy, "space-1", 2, id)
	served := policy.GetServedSpace()[0]
	other := testSessionEntry(1, "other-account", "other-session")

	// Find the session at the recorded index.
	entry := findServedSession([]*core_session.SessionListEntry{other, testSessionEntry(2, "account", "session")}, served)
	if entry.GetSessionIndex() != 2 {
		t.Fatalf("session found at index %d, want 2", entry.GetSessionIndex())
	}

	// Find it at index 1 after the earlier session leaves.
	entry = findServedSession([]*core_session.SessionListEntry{testSessionEntry(1, "account", "session")}, served)
	if entry.GetSessionIndex() != 1 {
		t.Fatalf("shifted session found at index %d, want 1", entry.GetSessionIndex())
	}

	// A new session at the recorded index does not take the Space over.
	list := []*core_session.SessionListEntry{other, testSessionEntry(2, "account", "new-session")}
	if entry := findServedSession(list, served); entry != nil {
		t.Fatalf("session %v took the gone session's place", entry.GetSessionRef())
	}

	// The session ID names the session within its account only.
	list = []*core_session.SessionListEntry{testSessionEntry(2, "other-account", "session")}
	if entry := findServedSession(list, served); entry != nil {
		t.Fatalf("session of another account took the place: %v", entry.GetSessionRef())
	}

	// A legacy entry resolves by index, and is gone when the index is empty.
	legacy := &device_policy.ServedSpace{SpaceId: "space-2", SessionIndex: 2}
	if entry := findServedSession([]*core_session.SessionListEntry{other, testSessionEntry(2, "account", "session")}, legacy); entry.GetSessionIndex() != 2 {
		t.Fatalf("legacy session = %v, want index 2", entry)
	}
	if entry := findServedSession([]*core_session.SessionListEntry{other}, legacy); entry != nil {
		t.Fatalf("legacy session found at empty index: %v", entry.GetSessionRef())
	}
}
