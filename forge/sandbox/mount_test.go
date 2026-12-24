package forge_sandbox_test

import (
	"strings"
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// volumeMount returns a cache volume mount.
func volumeMount(name, target string) *forge_sandbox.Mount {
	return &forge_sandbox.Mount{
		Kind:   forge_sandbox.MountKind_MOUNT_KIND_CACHE,
		Target: target,
		Cache: &forge_sandbox.CacheMount{
			RepoObjectKey: "repo/app",
			Directory:     &forge_sandbox.CacheMount_Volume{Volume: &forge_sandbox.CacheVolume{Name: name}},
		},
	}
}

// ignoredMount returns an ignored-directory cache mount.
func ignoredMount(workdir, target string) *forge_sandbox.Mount {
	return &forge_sandbox.Mount{
		Kind:   forge_sandbox.MountKind_MOUNT_KIND_CACHE,
		Target: target,
		Cache: &forge_sandbox.CacheMount{
			RepoObjectKey: "repo/app",
			Directory:     &forge_sandbox.CacheMount_Ignored{Ignored: &forge_sandbox.IgnoredDir{WorkdirObjectKey: workdir}},
		},
	}
}

// TestCacheMountValidation checks that a cache mount cannot name a host path in
// any field, and that an ignored directory lies inside its workdir.
func TestCacheMountValidation(t *testing.T) {
	// edit returns a valid volume mount changed by fn.
	edit := func(fn func(m *forge_sandbox.Mount)) *forge_sandbox.Mount {
		m := volumeMount("go-build", "/cache")
		fn(m)
		return m
	}
	workdir := &forge_sandbox.Mount{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/work", Target: "/work"}
	for _, test := range []struct {
		// name labels the case.
		name string
		// mounts is the spec's mount list.
		mounts []*forge_sandbox.Mount
		// refused is part of the expected error, or empty for a valid spec.
		refused string
	}{
		{name: "volume", mounts: []*forge_sandbox.Mount{volumeMount("go-build", "/cache")}},
		{name: "ignored", mounts: []*forge_sandbox.Mount{workdir, ignoredMount("fs/work", "/work/web/node_modules")}},
		{name: "host source", refused: "source must be empty", mounts: []*forge_sandbox.Mount{edit(func(m *forge_sandbox.Mount) { m.Source = "/etc" })}},
		{name: "no cache", refused: "repo_object_key", mounts: []*forge_sandbox.Mount{edit(func(m *forge_sandbox.Mount) { m.Cache = nil })}},
		{name: "no repo", refused: "repo_object_key", mounts: []*forge_sandbox.Mount{edit(func(m *forge_sandbox.Mount) { m.Cache.RepoObjectKey = "" })}},
		{name: "no directory", refused: "volume or ignored", mounts: []*forge_sandbox.Mount{edit(func(m *forge_sandbox.Mount) { m.Cache.Directory = nil })}},
		{name: "parent name", refused: "volume name", mounts: []*forge_sandbox.Mount{volumeMount("..", "/cache")}},
		{name: "path name", refused: "volume name", mounts: []*forge_sandbox.Mount{volumeMount("a/../../etc", "/cache")}},
		{name: "absolute name", refused: "volume name", mounts: []*forge_sandbox.Mount{volumeMount("/etc", "/cache")}},
		{name: "empty name", refused: "volume name", mounts: []*forge_sandbox.Mount{volumeMount("", "/cache")}},
		{name: "long name", refused: "volume name", mounts: []*forge_sandbox.Mount{volumeMount(strings.Repeat("a", 65), "/cache")}},
		{name: "unclean target", refused: "clean path", mounts: []*forge_sandbox.Mount{volumeMount("go-build", "/work/../etc")}},
		{name: "root target", refused: "clean path", mounts: []*forge_sandbox.Mount{volumeMount("go-build", "/")}},
		{name: "used target", refused: "already mounted", mounts: []*forge_sandbox.Mount{workdir, volumeMount("go-build", "/work")}},
		{name: "outside workdir", refused: "not inside", mounts: []*forge_sandbox.Mount{workdir, ignoredMount("fs/work", "/workspace/node_modules")}},
		{name: "other workdir", refused: "not inside", mounts: []*forge_sandbox.Mount{workdir, ignoredMount("fs/other", "/work/node_modules")}},
		{name: "before workdir", refused: "not inside", mounts: []*forge_sandbox.Mount{ignoredMount("fs/work", "/work/node_modules"), workdir}},
		{name: "cache on host bind", refused: "not a cache mount", mounts: []*forge_sandbox.Mount{edit(func(m *forge_sandbox.Mount) {
			m.Kind, m.Source = forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, "/data"
		})}},
		{name: "two unixfs mounts", mounts: []*forge_sandbox.Mount{workdir, {
			Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/work", Target: "/other",
		}}},
		{name: "same unixfs target", refused: "already mounted", mounts: []*forge_sandbox.Mount{workdir, {
			Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/other", Target: "/work/",
		}}},
		{name: "unknown kind", refused: "unknown mount kind", mounts: []*forge_sandbox.Mount{{Kind: 99, Source: "/etc", Target: "/data"}}},
	} {
		// Validate a spec that is valid apart from its mounts.
		spec := &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/init"},
			MilliCpu:       100,
			MemoryBytes:    1 << 20,
			Mounts:         test.mounts,
		}
		err := spec.Validate()
		if test.refused == "" && err != nil || test.refused != "" && (err == nil || !strings.Contains(err.Error(), test.refused)) {
			t.Errorf("%s: Validate = %v, want %q", test.name, err, test.refused)
		}
	}
}

// TestCacheMountNeedsBackendSupport checks that a backend that cannot mount
// caches refuses the spec instead of ignoring the mount.
func TestCacheMountNeedsBackendSupport(t *testing.T) {
	// Match a spec with one cache mount against a backend without them, then
	// with them.
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		Entrypoint:     []string{"/init"},
		MilliCpu:       100,
		MemoryBytes:    1 << 20,
		Mounts:         []*forge_sandbox.Mount{volumeMount("go-build", "/cache")},
	}
	caps := &forge_sandbox.BackendCapabilities{
		BackendId:             "test",
		IsolationFloor:        forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{forge_sandbox.NetworkMode_NETWORK_MODE_NONE},
	}
	if err := forge_sandbox.ValidateBackendCapabilities(spec, caps); err == nil || !strings.Contains(err.Error(), "cache mounts") {
		t.Fatalf("backend without cache mounts = %v", err)
	}
	caps.SupportsCacheMounts = true
	if err := forge_sandbox.ValidateBackendCapabilities(spec, caps); err != nil {
		t.Fatalf("backend with cache mounts = %v", err)
	}
}
