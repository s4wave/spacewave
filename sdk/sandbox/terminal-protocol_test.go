package s4wave_sandbox

import "testing"

// TestTerminalProtocolID checks deterministic sanitization for sandbox object keys.
func TestTerminalProtocolID(t *testing.T) {
	if got, want := string(TerminalProtocolID("sandbox/spacewave-os-kvm-desktop")), "alpha/sandbox/terminal/1/sandbox-spacewave-os-kvm-desktop"; got != want {
		t.Fatalf("TerminalProtocolID = %q, want %q", got, want)
	}
	if got, want := string(TerminalProtocolID("///")), "alpha/sandbox/terminal/1/sandbox"; got != want {
		t.Fatalf("TerminalProtocolID(empty) = %q, want %q", got, want)
	}
}
