package device_policy

import (
	"os"
	"strings"
	"testing"
)

// TestNodeTypeAllowList pins the allow list: a policy file with node type IDs
// reads back unchanged, and an empty or duplicate ID is rejected.
func TestNodeTypeAllowList(t *testing.T) {
	// Write and read back a policy with an allow list.
	stateRoot := t.TempDir()
	policy := &DevicePolicy{
		Revision:   1,
		NodeTypeId: []string{"tcp-port", "local-port"},
		LaunchApproval: []*LaunchApproval{
			{SpaceId: "space-a", HostExecution: true, AllowedChildModels: []string{"@fast"}},
		},
	}
	if err := WriteFile(stateRoot, policy); err != nil {
		t.Fatal(err)
	}
	read, err := ReadFile(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !read.EqualVT(policy) {
		t.Fatalf("allow list changed on disk: %+v", read)
	}

	// A Space without an entry gets only the isolated launcher.
	if !read.LaunchApprovalFor("space-a").GetHostExecution() || read.LaunchApprovalFor("space-b").GetHostExecution() {
		t.Fatalf("launch approval lookup wrong: %+v", read.GetLaunchApproval())
	}

	// Reject each malformed list with its own error.
	cases := map[string]struct {
		ids  []string
		want string
	}{
		"empty id":  {[]string{" "}, "node type id is required"},
		"duplicate": {[]string{"tcp-port", "tcp-port"}, "duplicate device policy node type"},
	}
	for name, tc := range cases {
		err := Validate(&DevicePolicy{NodeTypeId: tc.ids})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: expected %q error, got %v", name, tc.want, err)
		}
	}

	// Reject each malformed launch approval with its own error.
	approvals := map[string]struct {
		approvals []*LaunchApproval
		want      string
	}{
		"no space":         {[]*LaunchApproval{{HostExecution: true}}, "space id is required"},
		"repeated space":   {[]*LaunchApproval{{SpaceId: "a"}, {SpaceId: "a"}}, "duplicate device policy launch approval"},
		"empty model":      {[]*LaunchApproval{{SpaceId: "a", AllowedChildModels: []string{""}}}, "empty child model"},
		"repeated model":   {[]*LaunchApproval{{SpaceId: "a", AllowedChildModels: []string{"m", "m"}}}, "repeats child model"},
		"empty gateway":    {[]*LaunchApproval{{SpaceId: "a", SessionGatewayPluginIds: []string{""}}}, "empty session gateway plugin"},
		"empty signer":     {[]*LaunchApproval{{SpaceId: "a", ImageSignerIds: []string{""}}}, "empty image signer"},
		"malformed signer": {[]*LaunchApproval{{SpaceId: "a", ImageSignerIds: []string{"not a peer"}}}, "image signer \"not a peer\""},
		"repeated signer":  {[]*LaunchApproval{{SpaceId: "a", ImageSignerIds: []string{"x", "x"}}}, "repeats image signer"},
		"repeated gateway": {[]*LaunchApproval{{SpaceId: "a", SessionGatewayPluginIds: []string{"glados-matrix", "glados-matrix"}}}, "repeats session gateway plugin"},
	}
	for name, tc := range approvals {
		err := Validate(&DevicePolicy{LaunchApproval: tc.approvals})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: expected %q error, got %v", name, tc.want, err)
		}
	}

	// Verify session gateway plugin permissions round-trip and check space and plugin IDs.
	gwPolicy := &DevicePolicy{LaunchApproval: []*LaunchApproval{
		{SpaceId: "space-a", SessionGatewayPluginIds: []string{"glados-matrix"}},
	}}
	if err := WriteFile(stateRoot, gwPolicy); err != nil {
		t.Fatal(err)
	}
	gwStore, err := NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !gwStore.PermitsSessionGatewayPlugin("space-a", "glados-matrix") {
		t.Fatal("expected glados-matrix gateway permission in space-a")
	}
	if gwStore.PermitsSessionGatewayPlugin("space-b", "glados-matrix") || gwStore.PermitsSessionGatewayPlugin("space-a", "glados-core") {
		t.Fatal("unexpected gateway permission granted for wrong space or plugin")
	}
}

// TestLaunchApprovalAutoApprovePlugins verifies that auto_approve_plugins
// defaults to false, persists per Space, and never grants another Space.
func TestLaunchApprovalAutoApprovePlugins(t *testing.T) {
	// Nil and empty policies keep plugin auto-approval disabled.
	var nilPolicy *DevicePolicy
	var nilStore *PolicyStore
	if nilPolicy.AutoApprovesPlugins("space-a") || nilStore.AutoApprovesPlugins("space-a") {
		t.Fatal("nil policy or store must not auto-approve plugins")
	}

	// Write a policy opting only space-a into auto-approval and verify round-trip.
	stateRoot := t.TempDir()
	want := &DevicePolicy{
		Revision: 1,
		LaunchApproval: []*LaunchApproval{
			{SpaceId: "space-a", AutoApprovePlugins: true},
			{SpaceId: "space-b", HostExecution: true},
		},
	}
	if err := WriteFile(stateRoot, want); err != nil {
		t.Fatal(err)
	}
	store, err := NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	got := store.Snapshot()
	if !got.EqualVT(want) {
		t.Fatalf("persisted policy = %+v, want %+v", got, want)
	}
	if !store.AutoApprovesPlugins("space-a") || !got.AutoApprovesPlugins("space-a") {
		t.Fatal("expected space-a to auto-approve plugins")
	}
	if store.AutoApprovesPlugins("space-b") || store.AutoApprovesPlugins("space-c") || store.AutoApprovesPlugins("") {
		t.Fatal("unexpected auto-approve granted to non-opted-in or empty space")
	}

	// Reloading with auto_approve_plugins cleared disables auto-approval.
	disabled := &DevicePolicy{
		Revision:       2,
		LaunchApproval: []*LaunchApproval{{SpaceId: "space-a"}},
	}
	if err := WriteFile(stateRoot, disabled); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatal(err)
	}
	if store.AutoApprovesPlugins("space-a") {
		t.Fatal("expected space-a auto-approve to be disabled after reload")
	}
}

// TestServedSpaceSessionNaming pins how a served Space names its session: a
// legacy entry with only a session index and an entry with a full identity
// both round-trip through the file, and an entry with neither, or with half an
// identity, is rejected.
func TestServedSpaceSessionNaming(t *testing.T) {
	// Write and read back a legacy entry and an entry that names its session.
	stateRoot := t.TempDir()
	policy := &DevicePolicy{ServedSpace: []*ServedSpace{
		{SpaceId: "legacy", SessionIndex: 2},
		{SpaceId: "named", SessionIndex: 3, AccountId: "account", SessionId: "session"},
	}}
	if err := WriteFile(stateRoot, policy); err != nil {
		t.Fatal(err)
	}
	read, err := ReadFile(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !read.EqualVT(policy) {
		t.Fatalf("served spaces changed on disk: %+v", read.GetServedSpace())
	}
	if read.GetServedSpace()[0].HasSessionIdentity() || !read.GetServedSpace()[1].HasSessionIdentity() {
		t.Fatalf("session identity reported wrong: %+v", read.GetServedSpace())
	}

	// A policy file written before the identity fields still reads.
	data := `{"servedSpace":[{"spaceId":"legacy","sessionIndex":2}]}`
	if err := os.WriteFile(FilePath(stateRoot), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy, err := ReadFile(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got := legacy.GetServedSpace()[0]; got.GetSessionIndex() != 2 || got.HasSessionIdentity() {
		t.Fatalf("legacy served space = %+v", got)
	}

	// Reject an entry that names no session, or names half of one.
	cases := map[string]struct {
		served *ServedSpace
		want   string
	}{
		"no session":   {&ServedSpace{SpaceId: "a"}, "no session identity or index"},
		"only account": {&ServedSpace{SpaceId: "a", SessionIndex: 1, AccountId: "account"}, "only one of account id and session id"},
		"only session": {&ServedSpace{SpaceId: "a", SessionIndex: 1, SessionId: "session"}, "only one of account id and session id"},
	}
	for name, tc := range cases {
		err := Validate(&DevicePolicy{ServedSpace: []*ServedSpace{tc.served}})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: expected %q error, got %v", name, tc.want, err)
		}
	}
}

// TestReadFileIgnoresUnknownFields checks that only the allow list affects policy.
func TestReadFileIgnoresUnknownFields(t *testing.T) {
	for _, field := range []string{
		"forge_worker", "forgeWorker",
		"remote_shell", "remoteShell",
		"checkout_root", "checkoutRoot",
	} {
		t.Run(field, func(t *testing.T) {
			// Write a valid policy with an unknown capability field.
			stateRoot := t.TempDir()
			want := &DevicePolicy{Revision: 1, NodeTypeId: []string{"forge-worker"}}
			if err := WriteFile(stateRoot, want); err != nil {
				t.Fatal(err)
			}
			data := `{"revision":"1","nodeTypeId":["forge-worker"],"` + field + `":{"enabled":true}}`
			if err := os.WriteFile(FilePath(stateRoot), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}

			// Read only the declared fields through the production file API.
			got, err := ReadFile(stateRoot)
			if err != nil {
				t.Fatal(err)
			}
			if !got.EqualVT(want) {
				t.Fatalf("policy = %+v, want %+v", got, want)
			}
		})
	}
}

// TestDeviceFillPolicy verifies daemon-local fill defaults, persistence, and
// generic queue-depth and interactive backpressure checks.
func TestDeviceFillPolicy(t *testing.T) {
	// Nil and empty policies keep background fill disabled and cap queue depth at 2.
	var nilPolicy *DevicePolicy
	if nilPolicy.FillEnabled() || nilPolicy.EffectiveMaxFillQueueDepth() != DefaultMaxFillQueueDepth {
		t.Fatalf("nil defaults = enabled:%v maxDepth:%d", nilPolicy.FillEnabled(), nilPolicy.EffectiveMaxFillQueueDepth())
	}
	if blocked, _ := nilPolicy.FillBackpressured(0, false); !blocked {
		t.Fatal("nil fill policy must report backpressure")
	}
	zeroCapEnabled := &DevicePolicy{FillPolicy: &DeviceFillPolicy{FillEnabled: true}}
	if zeroCapEnabled.EffectiveMaxFillQueueDepth() != DefaultMaxFillQueueDepth {
		t.Fatalf("zero-cap default = %d, want %d", zeroCapEnabled.EffectiveMaxFillQueueDepth(), DefaultMaxFillQueueDepth)
	}
	if blocked, _ := zeroCapEnabled.FillBackpressured(2, false); !blocked {
		t.Fatal("zero-cap enabled policy must pause at default depth 2")
	}

	// Persisted opt-in policy enforces interactive lock and queue depth cap.
	stateRoot := t.TempDir()
	want := &DevicePolicy{
		Revision:   2,
		FillPolicy: &DeviceFillPolicy{FillEnabled: true, MaxFillQueueDepth: 3},
	}
	if err := WriteFile(stateRoot, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadFile(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !got.EqualVT(want) || !got.FillEnabled() || got.EffectiveMaxFillQueueDepth() != 3 {
		t.Fatalf("persisted fill policy = %+v, want %+v", got, want)
	}
	if blocked, reason := got.FillBackpressured(2, false); blocked {
		t.Fatalf("expected depth 2 < 3 to be ready, got blocked: %s", reason)
	}
	if blocked, _ := got.FillBackpressured(3, false); !blocked {
		t.Fatal("expected depth 3 == cap to pause fill")
	}
	if blocked, _ := got.FillBackpressured(0, true); !blocked {
		t.Fatal("expected active interactive session to pause fill")
	}

	// DesktopHostLocked honors "1", "false", and lock file paths.
	t.Setenv(DesktopHostLockEnv, "")
	if locked, _ := DesktopHostLocked(); locked {
		t.Fatal("unset lock env reported locked")
	}
	t.Setenv(DesktopHostLockEnv, "1")
	if locked, _ := DesktopHostLocked(); !locked {
		t.Fatal("lock env=1 reported unlocked")
	}
	lockFile := stateRoot + "/desktop.lock"
	t.Setenv(DesktopHostLockEnv, lockFile)
	if locked, _ := DesktopHostLocked(); locked {
		t.Fatal("missing lock file reported locked")
	}
	if err := os.WriteFile(lockFile, []byte("locked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if locked, _ := DesktopHostLocked(); !locked {
		t.Fatal("present lock file reported unlocked")
	}
}
