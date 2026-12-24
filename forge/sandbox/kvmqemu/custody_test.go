package sandbox_kvmqemu

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// TestIsOrphan checks which VMs count as having lost their daemon.
func TestIsOrphan(t *testing.T) {
	// Describe a host with one live daemon, one user service manager, and one
	// recycled PID that a dead daemon once had.
	table := make(map[int]hostProcess)
	add := func(pid, ppid int, command string) {
		table[pid] = hostProcess{pid: pid, ppid: ppid, command: command}
	}
	add(1, 0, "/sbin/init splash")
	add(900, 1, "/usr/lib/systemd/systemd --user")
	add(1000, 1, "/usr/bin/spacewave serve")
	add(2000, 1, "/usr/bin/unrelated")
	const qemu = "qemu -pidfile /run/vms/%/qemu.pid -name "
	add(10, 1000, qemu+"a.owner-1000")
	add(11, 1000, "/bin/sh wrapper -name b.owner-1000")
	add(12, 11, qemu+"b.owner-1000")
	add(13, 1, qemu+"c.owner-999")
	add(14, 900, qemu+"d.owner-999")
	add(15, 1, qemu+"e.owner-2000")
	add(16, 1, "qemu -pidfile /run/vms/old/qemu.pid")
	add(17, 900, "qemu -pidfile /run/vms/old/qemu.pid")
	add(18, 1000, "qemu -pidfile /run/vms/old/qemu.pid")

	// Check each VM against its expected custody.
	cases := []struct {
		name string
		pid  int
		want bool
	}{
		{"child of its daemon", 10, false},
		{"below a wrapper of its daemon", 12, false},
		{"adopted by init", 13, true},
		{"adopted by a user service manager", 14, true},
		{"owner PID reused by another program", 15, true},
		{"untagged, adopted by init", 16, true},
		{"untagged, adopted by a user service manager", 17, true},
		{"untagged, child of a daemon", 18, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isOrphan(table, table[tc.pid]); got != tc.want {
				t.Fatalf("isOrphan = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSpoofedCommandLine checks that kernel arguments from a spec, which the
// process table joins into the command line with spaces, cannot pose as the flags
// that tie a VM to its daemon, its directory, or its vsock CID.
func TestSpoofedCommandLine(t *testing.T) {
	// Build the command line of a VM whose kernel arguments hold every flag.
	req := &forge_sandbox.StartRequest{RuntimeID: "vm", Spec: &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		Entrypoint:     []string{"/init"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Backend: &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
			KernelPath:      "/boot/vmlinuz",
			VsockCid:        300,
			ExtraKernelArgs: "x.owner-1 -name x.owner-1 -pidfile /run/vms/other/qemu.pid vhost-vsock-pci,guest-cid=400",
		}},
	}}
	plan, err := buildLaunchPlan(req, "/run/vms/vm", HostCapabilities{KVMAvailable: true, QemuPath: "qemu"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	args := append(slices.Clone(plan.Args), "-name", ownerTag("vm"), "-incoming", "defer")
	command := "qemu " + strings.Join(args, " ")
	if !strings.Contains(command, "x.owner-1 -name x.owner-1") {
		t.Fatalf("kernel arguments are missing from %q", command)
	}

	// Read the daemon, directory and CID that the host itself wrote.
	if pid, ok := ownerPID(command); !ok || pid != os.Getpid() {
		t.Errorf("ownerPID = %d, %v, want this process %d", pid, ok, os.Getpid())
	}
	if !hasPIDFile(command, "/run/vms/vm/qemu.pid") || hasPIDFile(command, "/run/vms/other/qemu.pid") {
		t.Error("the VM is tied to the directory its kernel arguments name")
	}
	table := map[int]hostProcess{1: {pid: 1, command: "/sbin/init"}, 10: {pid: 10, ppid: 1, command: command}}
	if got := orphanRuntimeDirs(table, "/run/vms"); !slices.Equal(got, []string{"/run/vms/vm"}) {
		t.Errorf("orphanRuntimeDirs = %v, want the VM adopted by init", got)
	}
	if inUse := vsockCIDsInUse(table); !maps.Equal(inUse, map[uint32]struct{}{300: {}}) {
		t.Errorf("vsockCIDsInUse = %v, want 300", inUse)
	}
}

// TestSanitizeName checks that every runtime ID names a directory of its own below
// the base directory.
func TestSanitizeName(t *testing.T) {
	for id, want := range map[string]string{
		"":          "runtime",
		".":         "runtime",
		"..":        "runtime",
		"...":       "...",
		"../../etc": ".._.._etc",
		"vm-1.a_b":  "vm-1.a_b",
	} {
		if got := sanitizeName(id); got != want {
			t.Errorf("sanitizeName(%q) = %q, want %q", id, got, want)
		}
	}
}

// TestOrphanRuntimeDirs checks that the sweep finds only orphans directly under
// its own base directory.
func TestOrphanRuntimeDirs(t *testing.T) {
	table := map[int]hostProcess{
		1:  {pid: 1, command: "/sbin/init"},
		50: {pid: 50, ppid: 1, command: "spacewave serve"},
		10: {pid: 10, ppid: 1, command: "qemu -pidfile /run/vms/dead/qemu.pid -name dead.owner-9"},
		11: {pid: 11, ppid: 50, command: "qemu -pidfile /run/vms/live/qemu.pid -name live.owner-50"},
		12: {pid: 12, ppid: 1, command: "qemu -pidfile /run/vms-other/x/qemu.pid -name x.owner-9"},
		13: {pid: 13, ppid: 1, command: "qemu -pidfile /run/vms/../etc/qemu.pid -name y.owner-9"},
		15: {pid: 15, ppid: 1, command: "qemu -pidfile /run/vms/./qemu.pid -name z.owner-9"},
		14: {pid: 14, ppid: 1, command: "tail -f /run/vms/dead/serial.log"},
	}
	want := []string{"/run/vms/dead"}
	if got := orphanRuntimeDirs(table, "/run/vms"); !slices.Equal(got, want) {
		t.Fatalf("orphanRuntimeDirs = %v, want %v", got, want)
	}
}

// TestChooseVsockCID checks that a VM keeps a stable CID and moves off one that
// another VM holds.
func TestChooseVsockCID(t *testing.T) {
	// Read the CIDs in use from QEMU command lines.
	first := chooseVsockCID("vm-1", nil)
	if first != deterministicVsockCID("vm-1") {
		t.Fatalf("chooseVsockCID = %d, want the stable CID", first)
	}
	inUse := vsockCIDsInUse(map[int]hostProcess{
		7: {pid: 7, command: "qemu -device vhost-vsock-pci,guest-cid=300,id=v -nic none"},
		8: {pid: 8, command: "qemu -device vhost-vsock-pci,guest-cid=65000"},
	})
	if _, ok := inUse[300]; !ok || len(inUse) != 2 {
		t.Fatalf("vsockCIDsInUse = %v, want 300 and 65000", inUse)
	}

	// Take the next free CID, wrapping at the top of the range.
	taken := map[uint32]struct{}{first: {}, first + 1: {}}
	if got := chooseVsockCID("vm-1", taken); got != first+2 {
		t.Fatalf("chooseVsockCID with two taken = %d, want %d", got, first+2)
	}
	last := uint32(minVsockCID + vsockCIDCount - 1)
	all := make(map[uint32]struct{}, vsockCIDCount)
	for cid := first; cid <= last; cid++ {
		all[cid] = struct{}{}
	}
	if got := chooseVsockCID("vm-1", all); got != minVsockCID {
		t.Fatalf("chooseVsockCID past the end = %d, want %d", got, minVsockCID)
	}
}
