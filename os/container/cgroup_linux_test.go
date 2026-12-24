//go:build linux

package os_container

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestContainerCgroupLimits verifies a container's cgroup carries its CPU and
// memory limits, that remove deletes it, and that the cgroup of a daemon that
// died is swept while one no daemon named is kept. It needs permission to create
// cgroups.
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

	// Leave cgroups whose names hold that ID but no container name.
	foreign := []string{filepath.Join(parent, "4194305"), filepath.Join(parent, ".4194305")}
	for _, path := range foreign {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(path) })
	}

	// Create a limited cgroup and read the limits back.
	cg, err := newContainerCgroup(parent, "space/box", 1500, 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	pattern := filepath.Join(parent, "space_box-*."+strconv.Itoa(os.Getpid()))
	if ok, err := filepath.Match(pattern, cg.path); err != nil || !ok {
		t.Fatalf("path = %q, want a match of %q", cg.path, pattern)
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
	for _, path := range foreign {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("cgroup no daemon named: %v, want it kept", err)
		}
	}

	// Give a second container of the same name its own cgroup.
	twin, err := newContainerCgroup(parent, "space/box", 1500, 64<<20)
	if err != nil {
		t.Fatalf("second container of one name: %v", err)
	}
	if err := twin.remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cg.path); err != nil {
		t.Fatalf("first cgroup after the second was removed: %v", err)
	}

	// Remove fails while the cgroup has a child, and works once it does not.
	child := filepath.Join(cg.path, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := cg.remove(); err == nil {
		t.Fatal("removed a cgroup that has a child")
	}
	if err := os.Remove(child); err != nil {
		t.Fatal(err)
	}
	if err := cg.remove(); err != nil {
		t.Fatalf("second remove: %v", err)
	}
	if _, err := os.Stat(cg.path); !os.IsNotExist(err) {
		t.Fatalf("cgroup after remove: %v, want not exist", err)
	}
	if err := cg.remove(); err != nil {
		t.Fatalf("remove of a cgroup that is gone: %v", err)
	}

	// The kernel accepts the limits of the largest request.
	cg, err = newContainerCgroup(parent, "huge", math.MaxUint64, math.MaxUint64)
	if err != nil {
		t.Fatal(err)
	}
	if err := cg.remove(); err != nil {
		t.Fatal(err)
	}
}
