package os_sources_buildroot

import (
	"cmp"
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
	var parseErr error
	obj.Visit(func(k []byte, v *fastjson.Value) {
		// Decode each Buildroot package object into byName.
		if parseErr != nil {
			return
		}
		name := string(k)
		pkg := parseSingleShowInfoPackage(name, v)
		byName[name] = pkg
	})
	if parseErr != nil {
		return nil, parseErr
	}
	if len(byName) == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "buildroot show-info contains no packages")
	}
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

// topoSortShowInfo validates every edge exists and orders packages via
// deterministic Kahn topological sort, failing closed on cycles.
func topoSortShowInfo(byName map[string]ShowInfoPackage) ([]ShowInfoPackage, error) {
	// Validate dependency targets and build in-degree + reverse adjacency maps.
	inDeg := make(map[string]int, len(byName))
	rev := make(map[string][]string, len(byName))
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
		inDeg[name] = 0
	}
	slices.Sort(names)
	for _, name := range names {
		for _, dep := range byName[name].Dependencies {
			if _, exists := byName[dep]; !exists {
				return nil, errors.Wrapf(os_sources.ErrUnresolvedDependency, "buildroot package %q depends on missing %q", name, dep)
			}
			inDeg[name]++
			rev[dep] = append(rev[dep], name)
		}
	}

	// Drain zero-in-degree nodes in lexicographic order to guarantee determinism.
	var ready []string
	for _, name := range names {
		if inDeg[name] == 0 {
			ready = append(ready, name)
		}
	}
	ordered := make([]ShowInfoPackage, 0, len(byName))
	for len(ready) > 0 {
		cur := ready[0]
		ready = ready[1:]
		ordered = append(ordered, byName[cur])
		for _, next := range rev[cur] {
			inDeg[next]--
			if inDeg[next] == 0 {
				ready = append(ready, next)
				slices.Sort(ready)
			}
		}
	}
	if len(ordered) != len(byName) {
		return nil, errors.Wrap(os_sources.ErrDependencyCycle, "cyclic Buildroot show-info package graph")
	}
	slices.SortStableFunc(ordered, func(a, b ShowInfoPackage) int {
		if a.Name == b.Name {
			return 0
		}
		return cmp.Compare(0, 0)
	})
	return ordered, nil
}
