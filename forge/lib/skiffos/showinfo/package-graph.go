package forge_lib_skiffos_showinfo

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"sort"

	"github.com/aperturerobotics/fastjson"
)

// PackageGraph holds the parsed Buildroot show-info package DAG in topological
// build order with deterministic per-package reuse keys.
type PackageGraph struct {
	// Nodes maps package name to its PackageNode.
	Nodes map[string]*PackageNode
	// Order lists package names in topological order (dependencies first).
	Order []string
}

// ParseShowInfo parses Buildroot "make show-info" JSON, topologically sorts
// packages, and computes each package's ReuseKey from configHash, its version,
// and its dependencies' ReuseKeys.
func ParseShowInfo(raw []byte, configHash string) (*PackageGraph, error) {
	// Parse the show-info JSON object into package nodes with fastjson.
	val, err := fastjson.ParseBytes(raw)
	if err != nil {
		return nil, err
	}
	obj, err := val.Object()
	if err != nil {
		return nil, err
	}
	nodes := make(map[string]*PackageNode, obj.Len())
	obj.Visit(func(key []byte, v *fastjson.Value) {
		// Decode each package's metadata and sorted dependency lists.
		name := string(key)
		deps := parseStringArray(v.GetArray("dependencies"))
		rdeps := parseStringArray(v.GetArray("reverse_dependencies"))
		sort.Strings(deps)
		sort.Strings(rdeps)
		nodes[name] = &PackageNode{
			Name:                name,
			Type:                string(v.GetStringBytes("type")),
			Version:             string(v.GetStringBytes("version")),
			Dependencies:        deps,
			ReverseDependencies: rdeps,
		}
	})
	if len(nodes) == 0 {
		return nil, errors.New("showinfo: package graph is empty")
	}

	// Topologically sort packages so every dependency precedes its dependents.
	order, err := topoSort(nodes)
	if err != nil {
		return nil, err
	}

	// Compute deterministic reuse keys in topological order.
	for _, name := range order {
		n := nodes[name]
		h := sha256.New()
		_, _ = h.Write([]byte(configHash + "\x00" + n.Name + "\x00" + n.Type + "\x00" + n.Version + "\x00"))
		for _, dep := range n.Dependencies {
			if dn := nodes[dep]; dn != nil {
				_, _ = h.Write([]byte(dep + "=" + dn.ReuseKey + "\x00"))
			}
		}
		n.ReuseKey = hex.EncodeToString(h.Sum(nil))
	}
	return &PackageGraph{Nodes: nodes, Order: order}, nil
}

// AffectedClosure returns the sorted reverse-dependency closure (including the
// changed packages themselves) that must rebuild when changed packages update.
func (g *PackageGraph) AffectedClosure(changed []string) []string {
	// Walk reverse dependencies breadth-first from changed seeds.
	seen := make(map[string]struct{}, len(changed))
	queue := make([]string, 0, len(changed))
	for _, name := range changed {
		if _, ok := g.Nodes[name]; !ok {
			continue
		}
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			queue = append(queue, name)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, rdep := range g.Nodes[cur].ReverseDependencies {
			if _, ok := g.Nodes[rdep]; !ok {
				continue
			}
			if _, dup := seen[rdep]; !dup {
				seen[rdep] = struct{}{}
				queue = append(queue, rdep)
			}
		}
	}

	// Emit affected packages in topological build order.
	out := make([]string, 0, len(seen))
	for _, name := range g.Order {
		if _, ok := seen[name]; ok {
			out = append(out, name)
		}
	}
	return out
}

// topoSort orders package names with dependencies first, breaking ties
// alphabetically, and returns an error on a dependency cycle.
func topoSort(nodes map[string]*PackageNode) ([]string, error) {
	// Compute in-degrees over edges present in nodes.
	inDeg := make(map[string]int, len(nodes))
	rdeps := make(map[string][]string, len(nodes))
	for name, n := range nodes {
		inDeg[name] = 0
		for _, dep := range n.Dependencies {
			if _, ok := nodes[dep]; ok {
				inDeg[name]++
				rdeps[dep] = append(rdeps[dep], name)
			}
		}
	}

	// Kahn's algorithm with deterministic sorted frontier.
	ready := make([]string, 0, len(nodes))
	for name, deg := range inDeg {
		if deg == 0 {
			ready = append(ready, name)
		}
	}
	sort.Strings(ready)
	order := make([]string, 0, len(nodes))
	for len(ready) > 0 {
		cur := ready[0]
		ready = ready[1:]
		order = append(order, cur)
		for _, next := range rdeps[cur] {
			inDeg[next]--
			if inDeg[next] == 0 {
				at, _ := slices.BinarySearch(ready, next)
				ready = slices.Insert(ready, at, next)
			}
		}
	}
	if len(order) != len(nodes) {
		return nil, errors.New("showinfo: dependency cycle detected")
	}
	return order, nil
}

// parseStringArray extracts string values from a fastjson array.
func parseStringArray(vals []*fastjson.Value) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if b, err := v.StringBytes(); err == nil {
			out = append(out, string(b))
		}
	}
	return out
}
