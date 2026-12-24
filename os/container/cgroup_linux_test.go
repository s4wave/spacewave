//go:build linux

package os_container

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestContainerCgroupLimits verifies a container's cgroup carries its CPU and
// memory limits, that remove deletes it, and that the cgroup of a daemon that
// died is swept. It needs permission to create cgroups.
func TestContainerCgroupLimits(t *testing.T) {
	// Skip where this process cannot create cgroups.
	if err := CheckCgroupLimits(); err != nil {
		t.Skip(err)
	}
	parent := filepath.Join(cgroupRoot, "spacewave-sandbox-test")
	t.Cleanup(func() { _ = os.Remove(parent) })

	// Leave a cgroup named for a process ID above the kernel's limit.
	stale := filepath.Join(parent, "stale.4194305")
	if err := delegateCgroupControllers(parent); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create a limited cgroup and read the limits back.
	cg, err := newContainerCgroup(parent, "space/box", 1500, 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(parent, "space_box."+strconv.Itoa(os.Getpid())); cg.path != want {
		t.Fatalf("path = %q, want %q", cg.path, want)
	}
	for file, want := range map[string]string{"cpu.max": "150000 100000", "memory.max": "67108864"} {
		raw, err := os.ReadFile(filepath.Join(cg.path, file))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(raw)); got != want {
			t.Fatalf("%s = %q, want %q", file, got, want)
		}
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale cgroup: %v, want not exist", err)
	}

	// Remove deletes the cgroup.
	if err := cg.remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cg.path); !os.IsNotExist(err) {
		t.Fatalf("cgroup after remove: %v, want not exist", err)
	}
}
