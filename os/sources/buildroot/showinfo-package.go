package os_sources_buildroot

import (
	"maps"
	"slices"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// ShowInfoPackage represents one parsed package node from Buildroot's
// "make show-info" JSON output.
type ShowInfoPackage struct {
	// Name is the Buildroot package key (for example, "busybox", "linux").
	Name string
	// Type is the Buildroot package type ("target", "host", or "rootfs").
	Type string
	// Version is the upstream package version string.
	Version string
	// Licenses is the declared Buildroot license expression.
	Licenses string
	// Virtual reports whether this package is a Buildroot virtual package.
	Virtual bool
	// Dependencies lists direct Buildroot package dependency names.
	Dependencies []string
	// DownloadSHA256 holds the first verified SHA-256 download hash if listed.
	DownloadSHA256 string
	// SourceFilename holds the primary source tarball filename if listed.
	SourceFilename string
}

// ParseShowInfoGraph parses raw Buildroot show-info JSON via fastjson, checks
// for unresolved edges and dependency cycles, and returns packages in
// deterministic Kahn topological order.
func ParseShowInfoGraph(raw []byte) ([]ShowInfoPackage, error) {
	// Parse top-level JSON object using fastjson without encoding/json.
	if len(raw) == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "buildroot show-info JSON is empty")
	}
	var parser fastjson.Parser
	val, err := parser.ParseBytes(raw)
	if err != nil {
		return nil, errors.Wrapf(os_sources.ErrInvalidPin, "parse buildroot show-info JSON: %v", err)
	}
	obj, err := val.Object()
	if err != nil || obj.Len() == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "buildroot show-info JSON must be a non-empty object")
	}

	// Extract every package entry and its declared dependencies.
	byName := make(map[string]ShowInfoPackage, obj.Len())
	obj.Visit(func(k []byte, v *fastjson.Value) {
		name := string(k)
		byName[name] = parseSingleShowInfoPackage(name, v)
	})
	return topoSortShowInfo(byName)
}

// parseSingleShowInfoPackage extracts typed fields from one show-info object.
func parseSingleShowInfoPackage(name string, v *fastjson.Value) ShowInfoPackage {
	// Extract basic metadata fields and sorted unique dependencies.
	pkg := ShowInfoPackage{
		Name:     name,
		Type:     string(v.GetStringBytes("type")),
		Version:  string(v.GetStringBytes("version")),
		Licenses: string(v.GetStringBytes("licenses")),
		Virtual:  v.GetBool("virtual"),
	}
	if deps := v.GetArray("dependencies"); len(deps) > 0 {
		seen := make(map[string]struct{}, len(deps))
		for _, d := range deps {
			dn := string(d.GetStringBytes())
			if dn == "" || dn == name {
				continue
			}
			if _, dup := seen[dn]; !dup {
				seen[dn] = struct{}{}
				pkg.Dependencies = append(pkg.Dependencies, dn)
			}
		}
		slices.Sort(pkg.Dependencies)
	}

	// Extract primary source filename and sha256 hash from downloads array.
	for _, dl := range v.GetArray("downloads") {
		if pkg.SourceFilename == "" {
			pkg.SourceFilename = string(dl.GetStringBytes("source"))
		}
		for _, h := range dl.GetArray("hashes") {
			if strings.EqualFold(string(h.GetStringBytes("type")), "sha256") {
				pkg.DownloadSHA256 = strings.ToLower(string(h.GetStringBytes("value")))
				break
			}
		}
		if pkg.DownloadSHA256 != "" {
			break
		}
	}
	return pkg
}

// topoSortShowInfo validates every edge exists and orders packages
// dependencies first, failing closed on cycles.
func topoSortShowInfo(byName map[string]ShowInfoPackage) ([]ShowInfoPackage, error) {
	// Require every dependency to name a package in the graph.
	names := slices.Sorted(maps.Keys(byName))
	edges := make(map[string][]string, len(byName))
	for _, name := range names {
		for _, dep := range byName[name].Dependencies {
			if _, exists := byName[dep]; !exists {
				return nil, errors.Wrapf(os_sources.ErrUnresolvedDependency, "buildroot package %q depends on missing %q", name, dep)
			}
		}
		edges[name] = byName[name].Dependencies
	}

	// Order the packages, refusing a graph with a cycle.
	order, acyclic := os_sources.OrderDependencies(names, edges, nil)
	if !acyclic {
		return nil, errors.Wrap(os_sources.ErrDependencyCycle, "cyclic Buildroot show-info package graph")
	}
	ordered := make([]ShowInfoPackage, 0, len(order))
	for _, name := range order {
		ordered = append(ordered, byName[name])
	}
	return ordered, nil
}
