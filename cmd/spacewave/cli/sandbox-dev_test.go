//go:build !js

package spacewave_cli

import (
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// TestSandboxDevArgs checks that the development flags of sandbox create give an
// offline sandbox a signed root, a Workdir and caches.
func TestSandboxDevArgs(t *testing.T) {
	// Build the spec sandbox create would store.
	newSpec := func(rootKey string) *forge_sandbox.SandboxSpec {
		spec, err := buildSandboxSpecFromFlags(forge_sandbox.BackendS4fsNs, "", "", "", "", 1000, 1024, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := applySandboxWorkloadFlags(spec, rootKey, "", nil); err != nil {
			t.Fatal(err)
		}
		return spec
	}
	args := &sandboxDevArgs{release: "os/dev", repo: "repo/a", workdir: "fs/a", target: "/work"}
	spec := newSpec("")
	if err := args.apply(spec, []string{"node_modules"}); err != nil {
		t.Fatal(err)
	}

	// Check the root, the directory and the network.
	if spec.GetRoot().GetOsRelease().GetReleaseObjectKey() != "os/dev" || spec.GetWorkdir() != "/work" {
		t.Errorf("spec = %v", spec)
	}
	if spec.GetNetworkMode() != forge_sandbox.NetworkMode_NETWORK_MODE_NONE {
		t.Errorf("network = %s", spec.GetNetworkMode())
	}
	if mounts := spec.GetMounts(); len(mounts) < 3 || mounts[0].GetSource() != "fs/a" || mounts[1].GetTarget() != "/work/node_modules" {
		t.Errorf("mounts = %v", mounts)
	}

	// Refuse two roots and half a repository.
	if err := args.apply(newSpec("fs/root"), nil); err == nil {
		t.Error("accepted two roots")
	}
	if err := (&sandboxDevArgs{repo: "repo/a", target: "/work"}).apply(newSpec(""), nil); err == nil {
		t.Error("accepted a repository without a Workdir")
	}
}
