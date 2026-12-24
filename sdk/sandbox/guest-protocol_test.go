package s4wave_sandbox

import (
	"slices"
	"testing"

	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// TestGuestServices checks the allowlist against the guest's generated services,
// so a method that is added or renamed needs a decision here.
func TestGuestServices(t *testing.T) {
	// List every method the guest serves and those that must stay on the host.
	served := map[string][]string{
		guestbridge.SRPCGuestBridgeServiceServiceID:       guestbridge.NewSRPCGuestBridgeServiceHandler(nil, "").GetMethodIDs(),
		guestbridge.SRPCGuestUIInspectionServiceServiceID: guestbridge.NewSRPCGuestUIInspectionServiceHandler(nil, "").GetMethodIDs(),
	}
	hostOnly := []string{"Mount", "ForwardSpaceRPC"}

	// Each one is either allowed or kept on the host.
	for serviceID, methods := range served {
		for _, method := range methods {
			if GuestMethodAllowed(serviceID, method) == slices.Contains(hostOnly, method) {
				t.Errorf("%s/%s: allowed = %v", serviceID, method, GuestMethodAllowed(serviceID, method))
			}
		}
	}
	for serviceID, methods := range guestServices {
		for _, method := range methods {
			if !slices.Contains(served[serviceID], method) {
				t.Errorf("%s/%s is allowed but not served", serviceID, method)
			}
		}
	}
}

// TestGuestProtocolID checks that sandboxes whose names differ only in where they
// split, and the two relays of one sandbox, get different protocols.
func TestGuestProtocolID(t *testing.T) {
	seen := make(map[protocol.ID][2]string)
	for _, key := range [][2]string{{"space", "sandbox/a"}, {"space", "sandbox/a/b"}, {"space", "sandbox-a"}, {"spaces", "andbox/a"}, {"", "sandbox/a"}} {
		id := GuestProtocolID(key[0], key[1])
		if other, ok := seen[id]; ok || id == CommandProtocolID(key[0], key[1]) {
			t.Fatalf("%q shares protocol %s with %q or its commands", key, id, other)
		}
		seen[id] = key
	}
}
