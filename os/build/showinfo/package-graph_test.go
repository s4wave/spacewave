package os_build_showinfo

import (
	"errors"
	"slices"
	"testing"
)

// sampleShowInfoJSON models a realistic Buildroot make show-info graph with target,
// host, virtual, and rootfs packages, downloads, hashes, patches, and CPE metadata.
const sampleShowInfoJSON = `{
  "host-skeleton": {
    "type": "host",
    "name": "skeleton",
    "virtual": false,
    "version": "1.0",
    "licenses": "GPL-2.0+",
    "redistributable": true,
    "package_dir": "package/skeleton",
    "stamp_dir": "build/host-skeleton",
    "source_dir": "build/host-skeleton",
    "build_dir": "build/host-skeleton/",
    "dependencies": [],
    "reverse_dependencies": []
  },
  "host-gettext-tiny": {
    "type": "host",
    "name": "gettext-tiny",
    "virtual": false,
    "version": "0.3.2",
    "licenses": "MIT",
    "redistributable": true,
    "dl_dir": "gettext-tiny",
    "downloads": [
      {
        "source": "gettext-tiny-0.3.2.tar.gz",
        "uris": [
          "https+https://sources.buildroot.net/gettext-tiny"
        ]
      }
    ],
    "hashes": ["package/gettext-tiny/gettext-tiny.hash"],
    "package_dir": "package/gettext-tiny",
    "stamp_dir": "build/host-gettext-tiny-0.3.2",
    "source_dir": "build/host-gettext-tiny-0.3.2",
    "build_dir": "build/host-gettext-tiny-0.3.2/",
    "dependencies": ["host-skeleton"],
    "reverse_dependencies": []
  },
  "host-gettext": {
    "type": "host",
    "name": "gettext",
    "virtual": true,
    "package_dir": "package/gettext",
    "stamp_dir": "build/host-gettext",
    "source_dir": "build/host-gettext",
    "build_dir": "build/host-gettext/",
    "dependencies": ["host-gettext-tiny", "host-skeleton"],
    "reverse_dependencies": []
  },
  "glibc": {
    "type": "target",
    "name": "glibc",
    "virtual": false,
    "version": "2.40",
    "licenses": "LGPL-2.1+",
    "license_files": ["COPYING", "COPYING.LIB"],
    "redistributable": true,
    "dl_dir": "glibc",
    "downloads": [
      {
        "source": "glibc-2.40.tar.xz",
        "uris": ["https+https://ftp.gnu.org/gnu/glibc"]
      }
    ],
    "hashes": ["package/glibc/glibc.hash"],
    "package_dir": "package/glibc",
    "stamp_dir": "build/glibc-2.40",
    "source_dir": "build/glibc-2.40",
    "build_dir": "build/glibc-2.40/",
    "install_target": true,
    "install_staging": true,
    "install_images": false,
    "dependencies": ["host-skeleton"],
    "reverse_dependencies": [],
    "cpe-id": "cpe:2.3:a:gnu:glibc:2.40:-:*:*:*:*:*:*"
  },
  "zlib": {
    "type": "target",
    "name": "zlib",
    "virtual": false,
    "version": "1.3.1",
    "licenses": "Zlib",
    "license_files": ["LICENSE"],
    "redistributable": true,
    "dl_dir": "zlib",
    "downloads": [
      {
        "source": "zlib-1.3.1.tar.xz",
        "uris": ["https+https://zlib.net"]
      }
    ],
    "hashes": ["package/zlib/zlib.hash"],
    "package_dir": "package/zlib",
    "stamp_dir": "build/zlib-1.3.1",
    "source_dir": "build/zlib-1.3.1",
    "build_dir": "build/zlib-1.3.1/",
    "install_target": true,
    "install_staging": true,
    "install_images": false,
    "dependencies": ["glibc"],
    "reverse_dependencies": [],
    "cpe-id": "cpe:2.3:a:zlib:zlib:1.3.1:-:*:*:*:*:*:*"
  },
  "openssl": {
    "type": "target",
    "name": "openssl",
    "virtual": false,
    "version": "3.4.0",
    "licenses": "Apache-2.0",
    "license_files": ["LICENSE.txt"],
    "redistributable": true,
    "dl_dir": "openssl",
    "downloads": [
      {
        "source": "openssl-3.4.0.tar.gz",
        "uris": [
          "https+https://www.openssl.org/source",
          "https+https://sources.buildroot.net/openssl"
        ]
      }
    ],
    "hashes": ["package/openssl/openssl.hash"],
    "patches": [
      "external/patches/openssl/0001-deterministic-build.patch"
    ],
    "package_dir": "package/openssl",
    "stamp_dir": "build/openssl-3.4.0",
    "source_dir": "build/openssl-3.4.0",
    "build_dir": "build/openssl-3.4.0/",
    "install_target": true,
    "install_staging": true,
    "install_images": false,
    "dependencies": ["glibc", "zlib"],
    "reverse_dependencies": [],
    "cpe-id": "cpe:2.3:a:openssl:openssl:3.4.0:-:*:*:*:*:*:*",
    "ignore_cves": ["CVE-2024-0001"]
  },
  "busybox": {
    "type": "target",
    "name": "busybox",
    "virtual": false,
    "version": "1.38.0",
    "licenses": "GPL-2.0, bzip2-1.0.6",
    "license_files": ["LICENSE", "archival/libarchive/bz/LICENSE"],
    "redistributable": true,
    "dl_dir": "busybox",
    "downloads": [
      {
        "source": "busybox-1.38.0.tar.bz2",
        "uris": [
          "https+https://www.busybox.net/downloads",
          "https|urlencode+https://sources.buildroot.net/busybox"
        ]
      }
    ],
    "hashes": ["package/busybox/busybox.hash"],
    "patches": [
      "package/busybox/0001-networking.patch",
      "external/patches/busybox/0002-spacewave-init.patch"
    ],
    "package_dir": "package/busybox",
    "stamp_dir": "build/busybox-1.38.0",
    "source_dir": "build/busybox-1.38.0",
    "build_dir": "build/busybox-1.38.0/",
    "install_target": true,
    "install_staging": false,
    "install_images": false,
    "dependencies": ["glibc", "host-gettext", "openssl"],
    "reverse_dependencies": [],
    "cpe-id": "cpe:2.3:a:busybox:busybox:1.38.0:-:*:*:*:*:*:*",
    "ignore_cves": ["CVE-2022-28391", "CVE-2023-42366"]
  },
  "app-extra": {
    "type": "target",
    "name": "app-extra",
    "virtual": false,
    "version": "0.1.0",
    "licenses": "MIT",
    "redistributable": true,
    "package_dir": "external/package/app-extra",
    "stamp_dir": "build/app-extra-0.1.0",
    "source_dir": "build/app-extra-0.1.0",
    "build_dir": "build/app-extra-0.1.0/",
    "install_target": true,
    "install_staging": false,
    "install_images": false,
    "dependencies": ["openssl"],
    "reverse_dependencies": []
  },
  "rootfs-cpio": {
    "type": "rootfs",
    "install_images": true,
    "dependencies": ["busybox", "host-skeleton"]
  }
}`

// testBuildPins returns a valid BuildPins fixture covering all sample packages.
func testBuildPins() *BuildPins {
	return &BuildPins{
		GlobalConfigDigest:   "cfg-digest-v1",
		BuildrootRevision:    "skiff-860",
		SkiffOSRevision:      "9299be48",
		ContainerImageDigest: "sha256:container-v1",
		BuildEnvDigest:       "env-digest-v1",
		ResolverVersion:      "showinfo-v1",
		PackageConfigDigests: map[string]string{
			"busybox":   "busybox-cfg-v1",
			"openssl":   "openssl-cfg-v1",
			"app-extra": "app-extra-cfg-v1",
		},
		PatchDigests: map[string]string{
			"external/patches/openssl/0001-deterministic-build.patch": "patch-openssl-v1",
			"package/busybox/0001-networking.patch":                   "patch-bb-1-v1",
			"external/patches/busybox/0002-spacewave-init.patch":      "patch-bb-2-v1",
		},
		HashFileDigests: map[string]string{
			"package/busybox/busybox.hash": "hash-busybox-v1",
			"package/openssl/openssl.hash": "hash-openssl-v1",
		},
		SourceDigests: map[string]string{
			"busybox-1.38.0.tar.bz2": "src-busybox-v1",
			"openssl-3.4.0.tar.gz":   "src-openssl-v1",
		},
	}
}

// TestParseShowInfoRealFields verifies full Buildroot show-info decoding, reverse edges, and order.
func TestParseShowInfoRealFields(t *testing.T) {
	// Parse the realistic show-info fixture with valid build pins.
	pins := testBuildPins()
	graph, err := ParseShowInfo([]byte(sampleShowInfoJSON), pins)
	if err != nil {
		t.Fatalf("ParseShowInfo failed: %v", err)
	}

	// Verify package count, graph digest, and metadata across target, host, virtual, and rootfs nodes.
	if len(graph.Nodes) != 9 || len(graph.Order) != 9 {
		t.Fatalf("expected 9 nodes and 9 ordered items, got %d and %d", len(graph.Nodes), len(graph.Order))
	}
	if graph.GraphDigest == "" {
		t.Fatal("expected non-empty GraphDigest")
	}
	bb := graph.Nodes["busybox"]
	if bb.Type != "target" || bb.Version != "1.38.0" || !bb.InstallTarget || bb.InstallStaging {
		t.Fatalf("unexpected busybox metadata: %+v", bb)
	}
	if bb.CPEID != "cpe:2.3:a:busybox:busybox:1.38.0:-:*:*:*:*:*:*" {
		t.Fatalf("unexpected busybox CPEID: %q", bb.CPEID)
	}
	if len(bb.Downloads) != 1 || bb.Downloads[0].Source != "busybox-1.38.0.tar.bz2" {
		t.Fatalf("unexpected busybox downloads: %+v", bb.Downloads)
	}
	if !graph.Nodes["host-gettext"].Virtual || graph.Nodes["rootfs-cpio"].Type != "rootfs" {
		t.Fatalf("expected virtual host-gettext and rootfs rootfs-cpio")
	}

	// Verify reverse dependencies were recomputed and sorted from forward edges.
	expectedOpenSSLRev := []string{"app-extra", "busybox"}
	if !slices.Equal(graph.Nodes["openssl"].ReverseDependencies, expectedOpenSSLRev) {
		t.Fatalf("expected openssl reverse deps %v, got %v", expectedOpenSSLRev, graph.Nodes["openssl"].ReverseDependencies)
	}

	// Verify topological ordering places every dependency strictly before its dependent.
	pos := make(map[string]int, len(graph.Order))
	for i, name := range graph.Order {
		pos[name] = i
		if graph.Nodes[name].ReuseKey == "" {
			t.Fatalf("expected non-empty ReuseKey for %s", name)
		}
	}
	for name, node := range graph.Nodes {
		for _, dep := range node.Dependencies {
			if pos[dep] >= pos[name] {
				t.Fatalf("dependency %s (pos %d) did not precede %s (pos %d)", dep, pos[dep], name, pos[name])
			}
		}
	}
}

// TestParseShowInfoRejectsInvalidPinsAndEmptyGraph verifies pin and empty-graph guards.
func TestParseShowInfoRejectsInvalidPinsAndEmptyGraph(t *testing.T) {
	// Reject nil and incomplete build pins so parser version or config keys alone cannot authorize reuse.
	invalidCases := []*BuildPins{
		nil,
		{BuildrootRevision: "r1", BuildEnvDigest: "e1", ResolverVersion: "v1"},
		{GlobalConfigDigest: "c1", BuildEnvDigest: "e1", ResolverVersion: "v1"},
		{GlobalConfigDigest: "c1", BuildrootRevision: "r1", ResolverVersion: "v1"},
		{GlobalConfigDigest: "c1", BuildrootRevision: "r1", BuildEnvDigest: "e1"},
	}
	for i, pins := range invalidCases {
		_, err := ParseShowInfo([]byte(sampleShowInfoJSON), pins)
		if !errors.Is(err, ErrInvalidPins) {
			t.Fatalf("case %d: expected ErrInvalidPins, got %v", i, err)
		}
	}

	// Reject an empty JSON object with ErrEmptyGraph.
	_, err := ParseShowInfo([]byte(`{}`), testBuildPins())
	if !errors.Is(err, ErrEmptyGraph) {
		t.Fatalf("expected ErrEmptyGraph, got %v", err)
	}
}

// TestParseShowInfoRejectsUnresolvedEdge verifies missing dependencies return UnresolvedDependencyError.
func TestParseShowInfoRejectsUnresolvedEdge(t *testing.T) {
	// Parse a graph whose target package references a nonexistent library.
	raw := []byte(`{
		"busybox": {
			"type": "target",
			"dependencies": ["missing-lib"]
		}
	}`)
	_, err := ParseShowInfo(raw, testBuildPins())

	// Assert both ErrUnresolvedDependency and typed UnresolvedDependencyError fields.
	if !errors.Is(err, ErrUnresolvedDependency) {
		t.Fatalf("expected ErrUnresolvedDependency, got %v", err)
	}
	unresolvedErr, ok := errors.AsType[*UnresolvedDependencyError](err)
	if !ok {
		t.Fatalf("expected *UnresolvedDependencyError, got %T", err)
	}
	if unresolvedErr.Package != "busybox" || unresolvedErr.Dependency != "missing-lib" {
		t.Fatalf("unexpected UnresolvedDependencyError: %+v", unresolvedErr)
	}
}

// TestParseShowInfoDetectsCycleWithExactPath verifies cycle detection and exact cycle reporting.
func TestParseShowInfoDetectsCycleWithExactPath(t *testing.T) {
	// Parse a graph containing a deterministic three-node cycle plus an acyclic node.
	raw := []byte(`{
		"host-skeleton": {"type": "host", "dependencies": []},
		"alpha": {"type": "target", "dependencies": ["beta", "host-skeleton"]},
		"beta": {"type": "target", "dependencies": ["gamma"]},
		"gamma": {"type": "target", "dependencies": ["alpha"]}
	}`)
	_, err := ParseShowInfo(raw, testBuildPins())

	// Assert ErrDependencyCycle and the exact cycle path starting from alpha.
	if !errors.Is(err, ErrDependencyCycle) {
		t.Fatalf("expected ErrDependencyCycle, got %v", err)
	}
	cycleErr, ok := errors.AsType[*DependencyCycleError](err)
	if !ok {
		t.Fatalf("expected *DependencyCycleError, got %T", err)
	}
	expectedPath := []string{"alpha", "beta", "gamma", "alpha"}
	if !slices.Equal(cycleErr.Path, expectedPath) {
		t.Fatalf("expected cycle path %v, got %v", expectedPath, cycleErr.Path)
	}
}

// TestPackageGraphSubgraphAndQueries verifies Subgraph("busybox"), AffectedClosure, WhyNeeded, and predecessor keys.
func TestPackageGraphSubgraphAndQueries(t *testing.T) {
	// Parse the full sample graph.
	graph, err := ParseShowInfo([]byte(sampleShowInfoJSON), testBuildPins())
	if err != nil {
		t.Fatalf("ParseShowInfo failed: %v", err)
	}

	// Extract the busybox subgraph and verify unrelated packages are omitted.
	sub, err := graph.Subgraph([]string{"busybox"})
	if err != nil {
		t.Fatalf("Subgraph(busybox) failed: %v", err)
	}
	if _, exists := sub.Nodes["app-extra"]; exists {
		t.Fatal("expected app-extra to be excluded from busybox subgraph")
	}
	if _, exists := sub.Nodes["rootfs-cpio"]; exists {
		t.Fatal("expected rootfs-cpio to be excluded from busybox subgraph")
	}
	if len(sub.Nodes) != 7 {
		t.Fatalf("expected 7 nodes in busybox subgraph, got %d", len(sub.Nodes))
	}
	if sub.Nodes["busybox"].ReuseKey != graph.Nodes["busybox"].ReuseKey {
		t.Fatal("expected busybox ReuseKey to remain identical in subgraph")
	}
	if _, err := graph.Subgraph([]string{"does-not-exist"}); !errors.Is(err, ErrUnknownPackage) {
		t.Fatalf("expected ErrUnknownPackage for missing root, got %v", err)
	}

	// Verify AffectedClosure for openssl returns openssl and its reverse dependents in topological order.
	closure := graph.AffectedClosure([]string{"openssl"})
	expectedClosure := []string{"openssl", "app-extra", "busybox", "rootfs-cpio"}
	if !slices.Equal(closure, expectedClosure) {
		t.Fatalf("expected closure %v, got %v", expectedClosure, closure)
	}

	// Verify WhyNeeded returns shortest paths from top-level roots to zlib.
	why := graph.WhyNeeded("zlib", nil)
	expectedWhy := [][]string{
		{"app-extra", "openssl", "zlib"},
		{"rootfs-cpio", "busybox", "openssl", "zlib"},
	}
	if len(why) != len(expectedWhy) {
		t.Fatalf("expected %d why paths, got %v", len(expectedWhy), why)
	}
	for i := range expectedWhy {
		if !slices.Equal(why[i], expectedWhy[i]) {
			t.Fatalf("why path %d: expected %v, got %v", i, expectedWhy[i], why[i])
		}
	}

	// Verify ComputeReuseKeysWithPredecessors matches ReuseKeys when empty and updates downstream when overridden.
	baseline := sub.ComputeReuseKeysWithPredecessors(nil)
	if baseline["busybox"] != sub.Nodes["busybox"].ReuseKey {
		t.Fatal("expected empty predecessorDigests to match computed ReuseKey")
	}
	overridden := sub.ComputeReuseKeysWithPredecessors(map[string]string{
		"openssl": "actual-openssl-output-digest",
	})
	if overridden["busybox"] == baseline["busybox"] {
		t.Fatal("expected overriding openssl predecessor digest to change busybox effective reuse key")
	}
	if overridden["zlib"] != baseline["zlib"] {
		t.Fatal("expected unrelated predecessor zlib effective reuse key to remain unchanged")
	}
}
