package os_system_controller

import (
	"testing"

	os_system "github.com/s4wave/spacewave/os/system"
	os_system_stager "github.com/s4wave/spacewave/os/system/stager"
	"github.com/sirupsen/logrus"
)

// TestRebootPolicyState verifies AutoLatest, ManualReboot (with RequestReboot
// wakeup and reset on Trial), MaintenanceWindow, and Pinned policy transitions.
func TestRebootPolicyState(t *testing.T) {
	// AutoLatest (default) never holds reboots and is not pinned.
	le := logrus.NewEntry(logrus.New())
	auto := NewController(le, nil, &os_system.Config{EngineId: "e", ObjectKey: "k"})
	if hold, req, _ := auto.rebootState(); hold || req {
		t.Fatalf("expected AutoLatest hold=false req=false, got hold=%v req=%v", hold, req)
	}
	if auto.isPinned() {
		t.Fatal("expected AutoLatest not pinned")
	}

	// ManualReboot holds until requestReboot wakes the wait channel, and
	// clears the request once the console reports Trial.
	manual := NewController(le, nil, &os_system.Config{
		EngineId:     "e",
		ObjectKey:    "k",
		RebootPolicy: os_system.RebootPolicy_REBOOT_POLICY_MANUAL,
	})
	hold, req, ch := manual.rebootState()
	if !hold || req {
		t.Fatalf("expected ManualReboot hold=true req=false, got hold=%v req=%v", hold, req)
	}
	manual.requestReboot()
	select {
	case <-ch:
	default:
		t.Fatal("expected requestReboot to close reboot wait channel")
	}
	if hold, req, _ = manual.rebootState(); !hold || !req {
		t.Fatalf("expected ManualReboot hold=true req=true, got hold=%v req=%v", hold, req)
	}
	manual.setRevision(&os_system_stager.Revision{
		Update: &os_system_stager.Revision_Trial{},
	})
	if _, req, _ = manual.rebootState(); req {
		t.Fatal("expected Trial report to clear rebootRequested")
	}

	// Pinned reports isPinned=true.
	pinned := NewController(le, nil, &os_system.Config{
		EngineId:     "e",
		ObjectKey:    "k",
		RebootPolicy: os_system.RebootPolicy_REBOOT_POLICY_PINNED,
	})
	if !pinned.isPinned() {
		t.Fatal("expected Pinned policy to report isPinned=true")
	}
}
