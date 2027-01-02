package os_skiff_import

import "testing"

// TestParseSkiffCoreConfig verifies that classic skiff-core config.yaml
// containers convert deterministically into s4fs ContainerSpecs.
func TestParseSkiffCoreConfig(t *testing.T) {
	// Parse a two-container skiff-core YAML with mounts and flags.
	raw := []byte(`
containers:
  gitea:
    image: gitea/gitea:1.25.5
    workingDir: /data
    mounts:
      - /mnt/persist/gitea:/data
      - /etc/ssl/certs:/etc/ssl/certs:ro
  core:
    image: skiffos/skiff-core-ubuntu:latest
    privileged: true
    entrypoint: ["/lib/systemd/systemd"]
`)
	specs, err := ParseSkiffCoreConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 2 {
		t.Fatalf("expected 2 container specs, got %d", len(specs))
	}

	// Verify sorted order (core before gitea) and mapped fields.
	if specs[0].Name != "core" || !specs[0].Privileged || len(specs[0].Entrypoint) != 1 {
		t.Fatalf("unexpected core spec: %+v", specs[0])
	}
	if specs[1].Name != "gitea" || specs[1].WorkDir != "/data" || len(specs[1].Mounts) != 2 {
		t.Fatalf("unexpected gitea spec: %+v", specs[1])
	}
	if specs[1].Mounts[0].ReadOnly || !specs[1].Mounts[1].ReadOnly {
		t.Fatalf("unexpected mount read-only flags: %+v", specs[1].Mounts)
	}
}

// TestParseSkiffMountsReadsOptionLists requires "ro" to apply anywhere in a
// mount's option list.
func TestParseSkiffMountsReadsOptionLists(t *testing.T) {
	// Parse one mount per option list.
	mounts, err := parseSkiffMounts([]string{"/a:/a", "/a:/a:ro", "/a:/a:ro,Z", "/a:/a:z,ro", "/a:/a:rw,z"})
	if err != nil {
		t.Fatal(err)
	}

	// Require exactly the mounts that name ro to be read-only.
	for i, want := range []bool{false, true, true, true, false} {
		if mounts[i].ReadOnly != want {
			t.Errorf("mount %d read-only = %v, want %v", i, mounts[i].ReadOnly, want)
		}
	}
}
