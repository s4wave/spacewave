//go:build !js

package spacewave_cli

import "testing"

// TestOSQemuSubcommandsAndSHA256Sums verifies spacewave os qemu command wiring
// and SHA256SUMS parsing.
func TestOSQemuSubcommandsAndSHA256Sums(t *testing.T) {
	// Confirm spacewave os includes the qemu subcommand with expected actions.
	osCmd := newOSCommand(nil)
	var qemuCmdFound bool
	wantSubs := map[string]bool{
		"export":  false,
		"start":   false,
		"console": false,
		"status":  false,
		"stop":    false,
	}
	for _, sub := range osCmd.Subcommands {
		if sub.Name != "qemu" {
			continue
		}
		qemuCmdFound = true
		for _, qsub := range sub.Subcommands {
			if _, ok := wantSubs[qsub.Name]; ok {
				wantSubs[qsub.Name] = true
			}
		}
	}
	if !qemuCmdFound {
		t.Fatal("spacewave os missing qemu subcommand")
	}
	for name, seen := range wantSubs {
		if !seen {
			t.Fatalf("spacewave os qemu missing subcommand %q", name)
		}
	}

	// Verify SHA256SUMS parsing handles binary-mode stars and ./ prefixes.
	got := map[string]string{}
	parseSHA256Sums([]byte("AABBCC  ./bzImage\nddeeff *rootfs.cpio.lz4\n"), got)
	if got["bzImage"] != "aabbcc" {
		t.Fatalf("bzImage digest = %q, want aabbcc", got["bzImage"])
	}
	if got["rootfs.cpio.lz4"] != "ddeeff" {
		t.Fatalf("rootfs.cpio.lz4 digest = %q, want ddeeff", got["rootfs.cpio.lz4"])
	}
}
